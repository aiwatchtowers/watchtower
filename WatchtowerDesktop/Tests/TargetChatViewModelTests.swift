import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

private struct StubStreamError: LocalizedError {
    var errorDescription: String? { "CLI exploded" }
}

@MainActor
final class TargetChatViewModelTests: XCTestCase {
    /// A synchronous read: in an async test GRDB's async `read` overload
    /// would otherwise win inside an `XCTUnwrap` autoclosure.
    private func fetchTarget(_ manager: DatabaseManager, id: Int) throws -> Target? {
        try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) }
    }

    private func makeTarget(_ manager: DatabaseManager, intent: String) throws -> Target {
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: "ship feature", intent: intent,
                                     periodStart: "2026-06-01", periodEnd: "2026-06-30")
        }
        return try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
    }

    /// A chat VM wired to a real conversation row. The VM adopts a conversation
    /// the container resolved for it, so the tab has to exist first.
    private func makeChat(
        target: Target,
        vm: TargetsViewModel,
        manager: DatabaseManager,
        aiService: any AIServiceProtocol = MockClaudeService(),
        toolsAvailable: Bool = true
    ) throws -> TargetChatViewModel {
        let conversationID = try manager.dbPool.write { db -> Int64 in
            try ChatConversationQueries.create(
                db, title: "Task", contextType: "target", contextID: String(target.id)
            ).id
        }
        return TargetChatViewModel(target: target, viewModel: vm, dbManager: manager,
                                   conversationID: conversationID,
                                   aiService: aiService, toolsAvailable: toolsAvailable)
    }

    /// Synchronous DB helpers — inside an `async` test the trailing-closure
    /// `dbPool.read` resolves to GRDB's async overload, which XCTUnwrap's
    /// autoclosure cannot await; a sync function pins the sync overload.
    private func fetchTargetRow(_ manager: DatabaseManager, id: Int) throws -> Target? {
        try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) }
    }

    private func fetchConversationID(_ manager: DatabaseManager, targetID: Int) throws -> Int64? {
        try manager.dbPool.read { db in
            try ChatConversationQueries.fetchByContext(db, type: "target", id: String(targetID))?.id
        }
    }

    private func fetchPersistedMessages(_ manager: DatabaseManager, targetID: Int) throws -> [ChatMessageRecord] {
        try manager.dbPool.read { db in
            guard let conv = try ChatConversationQueries.fetchByContext(
                db, type: "target", id: String(targetID)
            ) else { return [] }
            return try ChatMessageQueries.fetchByConversation(db, conversationID: conv.id)
        }
    }

    /// A prompt the app wrote (a next-step button) is refused during a turn: it stays in the field and takes none of
    /// the owner's quotes. What the owner typed waits.
    func testAnAppWrittenPromptIsRefusedDuringATurnAndTheOwnersWaits() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "")
        let service = ScriptedAIService()
        let chat = try makeChat(target: target, vm: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                                manager: manager, aiService: service)
        chat.inputText = "one"
        chat.send()
        await chat.engine.started()
        XCTAssertTrue(chat.isStreaming)
        chat.engine.addQuote("a passage")
        let quotes = chat.engine.quotes
        let sends = chat.engine.ownSends

        chat.inputText = "the app's prompt"
        chat.send(queues: false)
        XCTAssertEqual(chat.inputText, "the app's prompt")
        XCTAssertEqual(chat.engine.waiting, [])
        XCTAssertEqual(chat.engine.quotes, quotes)
        XCTAssertEqual(chat.engine.ownSends, sends)

        chat.inputText = "typed by the owner"
        chat.send()
        XCTAssertEqual(chat.inputText, "")
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["typed by the owner"])
        chat.cancelStream()
        await chat.engine.finished()
    }

    func testSystemPromptIncludesIntentAndContract() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try manager.dbPool.write { db in try TestDatabase.insertWorkspace(db) }
        let target = try makeTarget(manager, intent: "get sign-off from design")

        let prompt = TargetChatViewModel.buildSystemPrompt(target: target, dbPool: manager.dbPool)
        XCTAssertTrue(prompt.contains("get sign-off from design"))
        XCTAssertTrue(prompt.contains("=== TASK ACTIONS ==="))
        XCTAssertTrue(prompt.contains("watchtower-action"))
        XCTAssertTrue(prompt.contains("create_child_target"))
        XCTAssertTrue(prompt.hasSuffix(ChatQuestionsContract.promptBlock), "the question card is taught here too")
        // The four newer kinds are documented.
        XCTAssertTrue(prompt.contains("update_title"))
        XCTAssertTrue(prompt.contains("update_priority"))
        XCTAssertTrue(prompt.contains("update_due"))
        XCTAssertTrue(prompt.contains("update_intent"))
        // Mode grammar: propose default, execute for directives, ambiguity → propose.
        XCTAssertTrue(prompt.contains("MODE — propose vs execute"))
        XCTAssertTrue(prompt.contains("\"mode\":\"execute\""))
        XCTAssertTrue(prompt.contains("\"mode\":\"propose\""))
        XCTAssertTrue(prompt.contains("When the message is ambiguous, propose"))
        // Mandate rule wording.
        XCTAssertTrue(prompt.contains("broad powers, narrow mandate"))
        // The mandate names the same boundary TargetTreeScope enforces at apply
        // — the vertical line, not the subtree it used to be (TGT-BRIEF-01).
        XCTAssertTrue(prompt.contains("task's vertical line"))
        XCTAssertFalse(prompt.contains("task's subtree"))
        XCTAssertTrue(prompt.contains("NEVER into actions"))
        // TASK ACTIONS scopes the blocks to the vertical line and sends other work to the write tools (ask #2094),
        // and still bans the provider's own to-do/task tools.
        XCTAssertTrue(prompt.contains("Changes to THIS task and its vertical line"))
        XCTAssertTrue(prompt.contains("Any other work item goes\nthrough the write tools under AGENT ACTIONS"))
        XCTAssertFalse(prompt.contains("Creating or changing tasks works ONLY through the blocks"))
        XCTAssertTrue(prompt.contains("never use any built-in\nto-do/task/sub-agent tool"))
    }

    /// A reply carrying an execute-mode action block is applied immediately —
    /// no Approve gate, no per-action follow-up AI turn — and exactly one
    /// persisted system message summarizes what was done.
    func testExecuteModeActionAutoAppliesWithOneSummaryMessage() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let reply = """
        Done — marked it done.
        ```watchtower-action
        { "type": "update_status", "status": "done", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let mock = MockClaudeService(events: [.sessionID("s1"), .text(reply), .done])
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        chat.inputText = "mark this done"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        // The DB row actually changed, without any user approval.
        let after = try XCTUnwrap(fetchTargetRow(manager, id: target.id))
        XCTAssertEqual(after.status, "done")
        XCTAssertEqual(chat.actionCards.count, 1)
        XCTAssertEqual(chat.actionCards.first?.state, .applied("set status to done"))
        // Exactly ONE system summary message in the transcript.
        let summaries = chat.messages.filter { $0.role == .system && $0.text.contains("Applied:") }
        XCTAssertEqual(summaries.count, 1)
        XCTAssertTrue(try XCTUnwrap(summaries.first).text.contains("set status to done"))
        // NO extra AI invocation (unlike approve's follow-up turn).
        XCTAssertEqual(mock.prompts.count, 1)
        // The summary is persisted through the same path as other system messages,
        // AFTER the assistant turn — the reloaded transcript keeps run order.
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        XCTAssertEqual(persisted.filter { $0.role == "system" && $0.text.contains("Applied:") }.count, 1)
        let assistantIdx = try XCTUnwrap(persisted.firstIndex { $0.role == "assistant" })
        let summaryIdx = try XCTUnwrap(persisted.firstIndex { $0.role == "system" && $0.text.contains("Applied:") })
        XCTAssertLessThan(assistantIdx, summaryIdx)
    }

    /// TGT-BRIEF-03: an execute block the model wrote before a tool call and
    /// revised after it is applied once, in its final version; the owner is
    /// told the draft was dropped.
    func testABlockRevisedAfterAToolCallIsAppliedOnceInItsFinalVersion() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let draft = """
        Adding it.
        ```watchtower-action
        { "type": "add_sub_item", "text": "first draft", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let revised = """

        Checked the board — better wording:
        ```watchtower-action
        { "type": "add_sub_item", "text": "checked wording", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let mock = MockClaudeService(events: [
            .sessionID("s1"), .text(draft),
            .toolStart(ChatToolStart(turnID: "query", id: "t1", name: "list_targets", argsJSON: "{}")),
            .toolEnd(ChatToolEnd(turnID: "query", id: "t1", ok: true, summary: "ok", sources: [])),
            .text(revised), .done
        ])
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)

        chat.inputText = "add a step"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        let after = try XCTUnwrap(fetchTargetRow(manager, id: target.id))
        XCTAssertEqual(after.decodedSubItems.map(\.text), ["checked wording"])
        XCTAssertEqual(chat.actionCards.count, 1)
        XCTAssertTrue(chat.messages.contains {
            $0.role == .system && $0.text.contains("1 action(s) written before a tool call were not used")
        })
    }

    /// A reply that is only a draft block before a tool call applies
    /// nothing and still shows a turn with the reason, not an empty-reply
    /// error.
    func testAReplyWithOnlyAPreToolDraftAppliesNothingAndSaysWhy() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let draft = """
        ```watchtower-action
        { "type": "add_sub_item", "text": "first draft", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let mock = MockClaudeService(events: [
            .sessionID("s1"), .text(draft),
            .toolStart(ChatToolStart(turnID: "query", id: "t1", name: "list_targets", argsJSON: "{}")),
            .toolEnd(ChatToolEnd(turnID: "query", id: "t1", ok: true, summary: "ok", sources: [])), .done
        ])
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)

        chat.inputText = "add a step"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        let after = try XCTUnwrap(fetchTargetRow(manager, id: target.id))
        XCTAssertTrue(after.decodedSubItems.isEmpty)
        XCTAssertTrue(chat.actionCards.isEmpty)
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        XCTAssertEqual(persisted.first { $0.role == "assistant" }?.text, "(no action proposed after the tool call)")
        XCTAssertTrue(persisted.contains { $0.role == "system" && $0.text.contains("written before a tool call") })
    }

    /// The VM is cached per target in an app-wide container and holds a `Target`
    /// VALUE, so a checklist edit made on the detail view around it (drag-
    /// reorder, tick, inline edit) would otherwise never reach the prompt: the
    /// model would address sub-items by an index and text that no longer exist.
    func testSendRendersTheCurrentChecklistNotTheSnapshotFromInit() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService()
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)

        // The world moves under the held VM.
        try await manager.dbPool.write { db in
            try TargetQueries.updateSubItems(db, id: target.id,
                                             subItems: [TargetSubItem(text: "Added after the VM was built", done: false)])
        }

        chat.inputText = "what's left?"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        let systemPrompt = try XCTUnwrap(mock.systemPrompts.compactMap { $0 }.first)
        XCTAssertTrue(systemPrompt.contains("Added after the VM was built"),
                      "the prompt rendered a stale checklist snapshot")
    }

    /// Execute mode is scoped to the chat's OWN target: an execute-mode action
    /// addressing another task on the vertical line — a legal address, the same
    /// one Approve would apply — still waits for the owner (TGT-BRIEF-03). The
    /// destructive kinds are the reason: nothing leaves this chat's target
    /// without the owner seeing the card first.
    func testExecuteModeDoesNotAutoApplyToAnotherTarget() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let root = try makeTarget(manager, intent: "x")
        let current = try makeChild(manager, parent: root)
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let reply = """
        Closing the parent.
        ```watchtower-action
        { "type": "update_status", "target_id": \(root.id), "status": "done", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let mock = MockClaudeService(events: [.sessionID("s1"), .text(reply), .done])
        let chat = try makeChat(target: current, vm: vm, manager: manager, aiService: mock)

        chat.inputText = "close the parent too"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        // The card is there and pending — nothing was written.
        XCTAssertEqual(chat.actionCards.count, 1)
        XCTAssertEqual(chat.actionCards.first?.state, .pending)
        let rootAfter = try XCTUnwrap(fetchTargetRow(manager, id: root.id))
        XCTAssertNotEqual(rootAfter.status, "done")
        XCTAssertFalse(chat.messages.contains { $0.role == .system && $0.text.contains("Applied:") })
        // The reply may claim it closed the parent — the model was told execute
        // means "applied immediately" — so the owner has to read otherwise.
        XCTAssertTrue(
            chat.messages.contains { $0.role == .system && $0.text.contains("NOT applied") },
            "a held execute action must be called out, not silently downgraded"
        )

        // Approving it still works — the narrowing is about the gate, not the reach.
        await chat.approve(try XCTUnwrap(chat.actionCards.first))
        await chat.engine.finished()
        let rootApproved = try XCTUnwrap(fetchTargetRow(manager, id: root.id))
        XCTAssertEqual(rootApproved.status, "done")
    }

    /// Two execute-mode actions in one reply where one succeeds and one fails
    /// at apply time (self-link passes validate() but the executor rejects it):
    /// ONE summary system message reports both outcomes, and the successful
    /// write actually landed in the DB.
    func testExecuteMixedSuccessAndFailureReportsBothInOneSummary() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let reply = """
        Doing both.
        ```watchtower-action
        { "type": "add_sub_item", "text": "draft reply", "mode": "execute", "reason": "owner instructed" }
        ```
        ```watchtower-action
        { "type": "link_target", "target_id": \(target.id), "relation": "blocks", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let mock = MockClaudeService(events: [.sessionID("s1"), .text(reply), .done])
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        chat.inputText = "add the step and link it"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        // The successful action landed in the DB.
        let after = try XCTUnwrap(fetchTargetRow(manager, id: target.id))
        XCTAssertTrue(after.decodedSubItems.contains { $0.text == "draft reply" })
        // One card applied, one failed.
        XCTAssertEqual(chat.actionCards.count, 2)
        XCTAssertEqual(chat.actionCards[0].state, .applied("added sub-item \"draft reply\""))
        if case .failed = chat.actionCards[1].state {} else {
            XCTFail("expected .failed, got \(String(describing: chat.actionCards[1].state))")
        }
        // A single summary message carries BOTH the applied and the failed part.
        let summaries = chat.messages.filter {
            $0.role == .system && ($0.text.contains("Applied:") || $0.text.contains("Failed:"))
        }
        XCTAssertEqual(summaries.count, 1)
        let summary = try XCTUnwrap(summaries.first)
        XCTAssertTrue(summary.text.contains("Applied:"))
        XCTAssertTrue(summary.text.contains("added sub-item"))
        XCTAssertTrue(summary.text.contains("Failed:"))
        XCTAssertTrue(summary.text.contains("link_target"))
    }

    /// A stream failure that is NOT a user cancellation must land in the
    /// persisted transcript (spec §7) — a reloaded conversation shows the run
    /// died instead of silently ending after the owner's message.
    func testStreamFailurePersistsFailureIntoTranscript() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(error: StubStreamError())
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        chat.inputText = "do the thing"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        XCTAssertEqual(chat.errorMessage, "CLI exploded")
        // The failure is the reply row itself — an error card that a reloaded
        // conversation still shows (status `error`, the run's own text) —
        // and no proposal is parsed out of a failed run.
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        let reply = try XCTUnwrap(persisted.last)
        XCTAssertEqual(reply.role, "assistant")
        XCTAssertEqual(reply.status, "error")
        XCTAssertEqual(reply.errorMessage, "CLI exploded")
        XCTAssertEqual(persisted.filter { $0.role == "user" }.map(\.text), ["do the thing"])
        XCTAssertTrue(chat.actionCards.isEmpty)
    }

    /// Regression pin: an action block with NO mode field keeps today's
    /// behavior exactly — a pending card, nothing applied, no summary message.
    func testNoModeActionStaysPendingAndUnapplied() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let reply = """
        I suggest we mark it done.
        ```watchtower-action
        { "type": "update_status", "status": "done", "reason": "looks finished" }
        ```
        """
        let mock = MockClaudeService(events: [.sessionID("s1"), .text(reply), .done])
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        chat.inputText = "what do you think?"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        XCTAssertEqual(chat.actionCards.count, 1)
        XCTAssertEqual(chat.actionCards.first?.state, .pending)
        let after = try XCTUnwrap(fetchTargetRow(manager, id: target.id))
        XCTAssertEqual(after.status, "todo") // unchanged
        XCTAssertFalse(chat.messages.contains { $0.role == .system && $0.text.contains("Applied:") })
        XCTAssertEqual(mock.prompts.count, 1)
    }

    /// A malformed execute-mode block (missing its required field) is never
    /// applied — it surfaces as the existing invalid-action warning instead.
    func testMalformedExecuteModeBlockNotApplied() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let reply = """
        Doing it.
        ```watchtower-action
        { "type": "update_status", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let mock = MockClaudeService(events: [.sessionID("s1"), .text(reply), .done])
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        chat.inputText = "mark this done"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        XCTAssertTrue(chat.actionCards.isEmpty)
        let after = try XCTUnwrap(fetchTargetRow(manager, id: target.id))
        XCTAssertEqual(after.status, "todo") // unchanged
        XCTAssertTrue(chat.messages.contains {
            $0.role == .system && $0.text.contains("Invalid action proposal")
        })
        XCTAssertFalse(chat.messages.contains { $0.role == .system && $0.text.contains("Applied:") })
        // The warning is persisted AFTER the assistant turn (transcript order).
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        let assistantIdx = try XCTUnwrap(persisted.firstIndex { $0.role == "assistant" })
        let warningIdx = try XCTUnwrap(persisted.firstIndex {
            $0.role == "system" && $0.text.contains("Invalid action proposal")
        })
        XCTAssertLessThan(assistantIdx, warningIdx)
    }

    /// The prompt must brief the model on its real toolset: MCP tools over the
    /// local database, nothing else. SQL recipes and the database path sent the
    /// model looking for shell/SQL tools it does not have — it then wasted the
    /// turn asking the user to "approve tool permissions".
    func testSystemPromptBriefsToolsAndBansLiveSources() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try manager.dbPool.write { db in try TestDatabase.insertWorkspace(db) }
        let target = try makeTarget(manager, intent: "x")

        let prompt = TargetChatViewModel.buildSystemPrompt(target: target, dbPool: manager.dbPool)
        XCTAssertTrue(prompt.contains("list_messages"))
        XCTAssertTrue(prompt.contains("search_knowledge"))
        XCTAssertTrue(prompt.contains(ChatPromptRules.knowledgeLinkRule), "search hits link via permalink or chunk_anchor")
        XCTAssertTrue(prompt.contains(ChatPromptRules.inboxSetupLinkRule))
        // The target chat has write tools and Quick Connections: its rule
        // does not call them unavailable.
        XCTAssertTrue(prompt.contains(ChatPromptRules.toolModeSourcesRule))
        XCTAssertFalse(prompt.contains(ChatPromptRules.noLiveSourcesRule))
        XCTAssertTrue(prompt.contains("Slack, mail, Jira, Confluence, calendar"), "Confluence is an indexed source")
        // Same wording as the Go link rule (internal/chat/blocks, pinned by
        // TestBuildSystemPrompt_NamesConfluenceSource).
        XCTAssertTrue(ChatPromptRules.knowledgeLinkRule.hasSuffix(
            "A Confluence hit links via its \"link\" (the page or attachment URL); "
                + "when its chunk_anchor is a URL, that is a deep link to the matching heading or comment."
        ))
        XCTAssertFalse(prompt.contains("same anchor fields"), "the old rule built links from namespaced ids")
        XCTAssertTrue(prompt.contains("list_targets"))
        XCTAssertTrue(prompt.contains("never ask the user to approve tool permissions"))
        // Task 3 fix round 2: the tool-mode rule replaced "NO live access"
        // (the target chat mounts Quick Connections); it still sends the
        // model to the local mirror first.
        XCTAssertTrue(prompt.contains("already mirrors Slack, Jira and Calendar"))
        XCTAssertFalse(prompt.contains("SELECT "), "SQL recipes imply a SQL tool that does not exist")
        XCTAssertFalse(prompt.contains(manager.dbPool.path), "the database path must stay out of the prompt")
    }

    func testApproveAppliesActionAndAppendsFollowUp() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let action = ProposedAction(type: .updateStatus, reason: "done", status: "done")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.finished()

        let after = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertEqual(after.status, "done")
        // card transitions to applied
        XCTAssertEqual(chat.actionCards.first?.state, .applied("set status to done"))
        // a follow-up turn is fed back into the conversation so the AI continues
        XCTAssertTrue(chat.messages.contains {
            $0.role == .system && $0.text.contains("Action applied")
        })
    }

    func testApproveOverridesCreateKind() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        // AI proposed a checkpoint (sub-item); user overrides to a full sub-task.
        let action = ProposedAction(type: .addSubItem, reason: "spin off", text: "Ping Bob")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card, as: .createChildTarget)
        await chat.engine.finished()

        let children = try await manager.dbPool.read { db in
            try Target.fetchAll(db, sql: "SELECT * FROM targets WHERE parent_id = ?", arguments: [target.id])
        }
        XCTAssertEqual(children.count, 1)
        XCTAssertEqual(children.first?.text, "Ping Bob")
        // and it did NOT become a sub-item
        let after = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertFalse(after.decodedSubItems.contains { $0.text == "Ping Bob" })
    }

    func testApproveWithFailedWriteMarksCardFailed() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        // An action missing its required field cannot be applied — the card must
        // surface .failed and the follow-up must NOT claim success.
        let action = ProposedAction(type: .updateStatus, reason: "x", status: nil)
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.finished()

        if case .failed = chat.actionCards.first?.state {} else {
            XCTFail("expected .failed, got \(String(describing: chat.actionCards.first?.state))")
        }
        XCTAssertTrue(chat.messages.contains {
            $0.role == .system && $0.text.contains("Action FAILED")
        })
        XCTAssertFalse(chat.messages.contains {
            $0.role == .system && $0.text.contains("Action applied")
        })
    }

    /// No turn resumes a session (#604 G11): a later turn sends the system
    /// prompt again — the live task context and the action grammar — and the
    /// earlier turns as the replay block.
    func testALaterTurnSendsTheSystemPromptAndTheReplay() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(eventSequence: [
            [.sessionID("s1"), .text("first reply"), .done],
            [.text("second reply"), .done]
        ])
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        chat.inputText = "hello"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        chat.inputText = "again"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        XCTAssertEqual(mock.prompts.count, 2)
        XCTAssertEqual(mock.prompts[0], "hello")
        XCTAssertTrue(mock.prompts[1].hasPrefix(EmbeddedChatReplay.header), mock.prompts[1])
        XCTAssertTrue(mock.prompts[1].contains("Owner: hello\nAssistant: first reply\n"), mock.prompts[1])
        XCTAssertTrue(mock.prompts[1].hasSuffix("again"))
        XCTAssertEqual(mock.systemPrompts.count, 2)
        for system in mock.systemPrompts {
            let text = try XCTUnwrap(system)
            XCTAssertTrue(text.contains("=== CURRENT TASK ==="))
            XCTAssertTrue(text.contains("=== TASK ACTIONS ==="))
        }
    }

    private func waitForStreamEnd(_ chat: TargetChatViewModel) async throws {
        await untilObserved { !chat.isStreaming }
    }

    // MARK: - Approve all

    func testApproveAllAppliesEveryPendingCardInOneFollowUp() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let msgID = UUID()
        chat.actionCards = [
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .updateStatus, reason: "r", status: "done"),
                             state: .pending),
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "Ping Bob"),
                             state: .pending),
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .updateProgress, reason: "r", progress: 40),
                             state: .pending)
        ]
        XCTAssertEqual(chat.pendingActionCount, 3)

        await chat.approveAll()
        await chat.engine.finished()

        XCTAssertTrue(chat.actionCards.allSatisfy {
            if case .applied = $0.state { return true } else { return false }
        }, "every card must end up applied, got \(chat.actionCards.map(\.state))")
        XCTAssertEqual(chat.pendingActionCount, 0)

        let after = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertEqual(after.status, "done")
        XCTAssertTrue(after.decodedSubItems.contains { $0.text == "Ping Bob" })

        // ONE follow-up turn for the whole batch, not one per card.
        let followUps = chat.messages.filter { $0.role == .system && $0.text.contains("Actions applied") }
        XCTAssertEqual(followUps.count, 1)
        XCTAssertTrue(try XCTUnwrap(followUps.first).text.contains("(3)"))
    }

    /// Sub-items live in one JSON column rewritten wholesale, so a batch must
    /// read the target back between writes — otherwise each card overwrites the
    /// previous one's sub-item and only the last survives.
    func testApproveAllKeepsEverySubItemFromTheBatch() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let msgID = UUID()
        chat.actionCards = ["Ping Bob", "Ping Ann", "Ping Joe"].map {
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: $0),
                             state: .pending)
        }

        await chat.approveAll()
        await chat.engine.finished()

        let after = try XCTUnwrap(fetchTarget(manager, id: target.id))
        let texts = after.decodedSubItems.map(\.text)
        XCTAssertEqual(texts.count, 3, "every sub-item must survive the batch, got \(texts)")
        for expected in ["Ping Bob", "Ping Ann", "Ping Joe"] {
            XCTAssertTrue(texts.contains(expected), "missing \(expected) in \(texts)")
        }
    }

    func testApproveAllLeavesAlreadyDecidedCardsUntouched() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let msgID = UUID()
        chat.actionCards = [
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .updateStatus, reason: "r", status: "done"),
                             state: .rejected),
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "Ping Bob"),
                             state: .pending)
        ]

        await chat.approveAll()
        await chat.engine.finished()

        XCTAssertEqual(chat.actionCards[0].state, .rejected)
        let after = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertEqual(after.status, "todo", "a rejected card must not be applied by Approve all")
        XCTAssertTrue(after.decodedSubItems.contains { $0.text == "Ping Bob" })
    }

    /// The inline "Approve all" sits above one turn's batch, so it must approve
    /// that turn's cards only — an earlier turn's still-undecided proposals stay
    /// pending, exactly as if the owner had never scrolled back to them.
    func testApproveAllScopedToOneMessageLeavesOtherBatchesPending() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let firstTurn = UUID()
        let secondTurn = UUID()
        chat.actionCards = [
            TargetActionCard(messageID: firstTurn,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "From the first turn"),
                             state: .pending),
            TargetActionCard(messageID: secondTurn,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "From the second turn"),
                             state: .pending)
        ]

        await chat.approveAll(messageID: secondTurn)
        await chat.engine.finished()

        XCTAssertEqual(chat.actionCards[0].state, .pending, "the other turn's batch must stay untouched")
        if case .applied = chat.actionCards[1].state {} else {
            XCTFail("the addressed turn's card should have been applied, got \(chat.actionCards[1].state)")
        }
        let after = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertTrue(after.decodedSubItems.contains { $0.text == "From the second turn" })
        XCTAssertFalse(after.decodedSubItems.contains { $0.text == "From the first turn" })
    }

    /// Approve all with nothing left to decide is a no-op, not an empty
    /// follow-up telling the assistant a batch was applied.
    func testApproveAllWithNoPendingCardsSaysNothing() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService()
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)

        chat.actionCards = [
            TargetActionCard(messageID: UUID(),
                             action: ProposedAction(type: .updateStatus, reason: "r", status: "done"),
                             state: .rejected)
        ]

        await chat.approveAll()
        await chat.engine.finished()

        XCTAssertEqual(chat.actionCards[0].state, .rejected)
        XCTAssertNil(chat.errorMessage)
        XCTAssertEqual(mock.prompts.count, 0, "no follow-up turn for an empty batch")
    }

    func testApproveAllReportsFailuresWithoutClaimingSuccess() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let msgID = UUID()
        chat.actionCards = [
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "Ping Bob"),
                             state: .pending),
            // missing `status` — cannot be applied
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .updateStatus, reason: "r", status: nil),
                             state: .pending)
        ]

        await chat.approveAll()
        await chat.engine.finished()

        if case .applied = chat.actionCards[0].state {} else {
            XCTFail("valid card must still apply, got \(chat.actionCards[0].state)")
        }
        if case .failed = chat.actionCards[1].state {} else {
            XCTFail("invalid card must fail, got \(chat.actionCards[1].state)")
        }
        let followUp = try XCTUnwrap(chat.messages.last { $0.role == .system })
        XCTAssertTrue(followUp.text.contains("Actions applied (1)"))
        XCTAssertTrue(followUp.text.contains("FAILED (1)"))
        XCTAssertTrue(followUp.text.contains("Do NOT assume"))
    }

    /// A big batch's follow-up is rendered in the transcript and sent to the AI
    /// verbatim — it must be a count, not a wall of 39 full item summaries.
    func testApproveAllBigBatchSendsCompactFollowUp() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let msgID = UUID()
        chat.actionCards = (0..<10).map { i in
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "Ping colleague number \(i)"),
                             state: .pending)
        }

        await chat.approveAll()
        await chat.engine.finished()

        let followUp = try XCTUnwrap(chat.messages.last { $0.role == .system })
        XCTAssertTrue(followUp.text.contains("Actions applied (10 of 10)"),
                      "big batch must report a count, got: \(followUp.text)")
        XCTAssertFalse(followUp.text.contains("Ping colleague number"),
                       "big batch must not echo per-item texts, got: \(followUp.text)")
    }

    /// Even when the big batch goes compact, failures stay itemized — the user
    /// and the AI both need to know exactly what did not land.
    func testApproveAllBigBatchStillItemizesFailures() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let msgID = UUID()
        var cards = (0..<9).map { i in
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "item \(i)"),
                             state: .pending)
        }
        // missing `status` — cannot be applied
        cards.append(TargetActionCard(messageID: msgID,
                                      action: ProposedAction(type: .updateStatus, reason: "r", status: nil),
                                      state: .pending))
        chat.actionCards = cards

        await chat.approveAll()
        await chat.engine.finished()

        let followUp = try XCTUnwrap(chat.messages.last { $0.role == .system })
        XCTAssertTrue(followUp.text.contains("Actions applied (9 of 10)"), "got: \(followUp.text)")
        XCTAssertTrue(followUp.text.contains("FAILED (1)"))
        XCTAssertTrue(followUp.text.contains("missing status"))
        XCTAssertTrue(followUp.text.contains("Do NOT assume"))
    }

    // MARK: - Batch summary helpers

    func testBatchBreakdownGroupsByKindInFirstAppearanceOrder() {
        let msgID = UUID()
        let cards = [
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .toggleSubItem, reason: "r", index: 0, match: "a", done: true),
                             state: .pending),
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .editSubItem, reason: "r", text: "b", index: 1, match: "b"),
                             state: .pending),
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .toggleSubItem, reason: "r", index: 2, match: "c", done: true),
                             state: .pending)
        ]
        XCTAssertEqual(cards.batchBreakdown, "2× check off · 1× edit")
    }

    func testBatchStateSummaryShowsOnlyNonZeroStates() {
        let msgID = UUID()
        let action = ProposedAction(type: .addSubItem, reason: "r", text: "x")
        let cards = [
            TargetActionCard(messageID: msgID, action: action, state: .applied("ok")),
            TargetActionCard(messageID: msgID, action: action, state: .applied("ok")),
            TargetActionCard(messageID: msgID, action: action, state: .failed("boom")),
            TargetActionCard(messageID: msgID, action: action, state: .pending)
        ]
        XCTAssertEqual(cards.batchStateSummary, "1 pending · 2 applied · 1 failed")
        // All-pending is the default state of a fresh batch — no summary line.
        let fresh = [TargetActionCard(messageID: msgID, action: action, state: .pending)]
        XCTAssertNil(fresh.batchStateSummary)
    }

    // MARK: - Deciding mid-stream

    /// A decision taken while a turn is streaming used to be impossible (the cards
    /// were disabled) because `sendFollowUp` dropped the message. The write must
    /// apply immediately and its follow-up must reach the assistant once the
    /// running turn ends — never be silently lost.
    func testApproveDuringStreamAppliesNowAndSendsFollowUpAfterTurnEnds() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        // The first turn stays open until released: a turn that streamed to
        // its end before the approval would take the follow-up itself.
        let mock = MockClaudeService(eventSequence: [
            [.sessionID("s1"), .text("first reply"), .done],
            [.text("second reply"), .done]
        ], thenAwaitsRelease: true)
        // A failed assertion before the release must not leave the stream parked.
        defer { mock.release() }
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        let action = ProposedAction(type: .updateStatus, reason: "r", status: "done")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]

        chat.inputText = "hello"
        chat.send()
        await chat.engine.finished()
        XCTAssertTrue(chat.isStreaming)

        await chat.approve(card)
        await chat.engine.finished()

        // Applied straight away — the DB write does not wait for the turn.
        XCTAssertEqual(chat.actionCards.first?.state, .applied("set status to done"))
        // A nested sync function keeps the read off GRDB's async overload.
        func storedStatus() throws -> String? {
            try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: target.id) }?.status
        }
        XCTAssertEqual(try storedStatus(), "done")
        XCTAssertTrue(chat.isStreaming, "the first turn is still running")
        XCTAssertEqual(mock.prompts.count, 1, "the follow-up waits for the running turn")

        mock.release()
        try await waitForStreamEnd(chat)

        // The queued follow-up went out as its own turn after the first finished.
        XCTAssertEqual(mock.prompts.count, 2)
        XCTAssertTrue(mock.prompts[1].contains("Action applied"))
    }

    /// Cancelling the turn must not lose a queued decision: it rides along with
    /// the user's next message instead.
    func testFollowUpQueuedDuringCancelledStreamRidesNextUserMessage() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        // Every turn streams, then hangs until cancelled: the approval's write
        // is awaited (board #670), so a turn that ended on its own meanwhile
        // would take the follow-up itself.
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("a reply")], thenHangs: true)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)

        let action = ProposedAction(type: .updateStatus, reason: "r", status: "done")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]

        chat.inputText = "hello"
        chat.send()
        await chat.engine.finished()
        await chat.approve(card)
        await chat.engine.finished()
        chat.cancelStream()
        await chat.engine.finished()
        // Cancelling must not auto-start another turn to drain the queue.
        XCTAssertFalse(chat.isStreaming)

        let promptsBefore = mock.prompts.count
        chat.inputText = "what now?"
        chat.send()
        await chat.engine.finished()
        await mock.untilCalls(promptsBefore + 1)
        XCTAssertTrue(mock.prompts.contains { $0.hasSuffix("what now?") })
        chat.cancelStream()
        await chat.engine.finished()

        // The user's message carries the queued decision with it. (The cancelled
        // turn may or may not have reached the service, so match by content.)
        let sent = try XCTUnwrap(mock.prompts.first { $0.hasSuffix("what now?") })
        XCTAssertTrue(sent.contains("Action applied"), "queued decision must ride the next message")
    }

    func testRejectMarksCardRejected() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService())

        let action = ProposedAction(type: .updateStatus, reason: "done", status: "done")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        chat.reject(card)
        await chat.engine.finished()

        XCTAssertEqual(chat.actionCards.first?.state, .rejected)
        XCTAssertTrue(chat.messages.contains {
            $0.role == .system && $0.text.contains("rejected")
        })
        let stored = try await manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: target.id) }
        let after = try XCTUnwrap(stored)
        XCTAssertEqual(after.status, "todo") // unchanged
    }

    // MARK: - Target-activity callback

    /// The host screen re-derives its next-step staleness badge from this hook;
    /// an approved action is target activity even before the follow-up turn runs.
    func testApproveNotifiesTargetActivity() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.text("Hello from Claude"), .done], thenAwaitsRelease: true)
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        addTeardownBlock { @MainActor in
            chat.onTargetActivity = nil
            mock.release()
            chat.stop()
            await chat.engine.finished()
        }
        let followUpEnded = expectation(description: "follow-up turn reports its own target activity")
        var notifications = 0
        chat.onTargetActivity = {
            notifications += 1
            if notifications == 2 { followUpEnded.fulfill() }
        }

        let action = ProposedAction(type: .updateStatus, reason: "done", status: "done")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.started()
        XCTAssertTrue(chat.isStreaming, "the follow-up is held before completion")

        XCTAssertEqual(notifications, 1, "the decision reports activity before the held follow-up ends")
        mock.release()
        await fulfillment(of: [followUpEnded])
        await chat.engine.finished()
        XCTAssertFalse(chat.isStreaming)
        XCTAssertEqual(notifications, 2, "the distinct completed follow-up reports one more activity")
    }

    /// A failed action is activity too — the screen must not keep showing a step
    /// derived from a state the chat has since tried to change.
    func testApproveNotifiesTargetActivityEvenWhenTheActionFails() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.text("Hello from Claude"), .done], thenAwaitsRelease: true)
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        addTeardownBlock { @MainActor in
            chat.onTargetActivity = nil
            mock.release()
            chat.stop()
            await chat.engine.finished()
        }
        let followUpEnded = expectation(description: "follow-up turn reports its own target activity")
        var notifications = 0
        chat.onTargetActivity = {
            notifications += 1
            if notifications == 2 { followUpEnded.fulfill() }
        }

        // No status at all — the executor rejects it.
        let action = ProposedAction(type: .updateStatus, reason: "r", status: nil)
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.started()
        XCTAssertTrue(chat.isStreaming, "the follow-up is held before completion")

        if case .failed = chat.actionCards.first?.state {} else {
            XCTFail("expected .failed, got \(String(describing: chat.actionCards.first?.state))")
        }
        XCTAssertEqual(notifications, 1, "the decision reports activity before the held follow-up ends")
        mock.release()
        await fulfillment(of: [followUpEnded])
        await chat.engine.finished()
        XCTAssertFalse(chat.isStreaming)
        XCTAssertEqual(notifications, 2, "the distinct completed follow-up reports one more activity")
    }

    /// Approve-all applies a batch in one pass, so it notifies once, not per card.
    func testApproveAllNotifiesTargetActivityOnce() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.text("Hello from Claude"), .done], thenAwaitsRelease: true)
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        addTeardownBlock { @MainActor in
            chat.onTargetActivity = nil
            mock.release()
            chat.stop()
            await chat.engine.finished()
        }
        let followUpEnded = expectation(description: "follow-up turn reports its own target activity")
        var notifications = 0
        chat.onTargetActivity = {
            notifications += 1
            if notifications == 2 { followUpEnded.fulfill() }
        }

        chat.actionCards = [
            TargetActionCard(messageID: UUID(),
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "one"),
                             state: .pending),
            TargetActionCard(messageID: UUID(),
                             action: ProposedAction(type: .addSubItem, reason: "r", text: "two"),
                             state: .pending)
        ]
        await chat.approveAll()
        await chat.engine.started()
        XCTAssertTrue(chat.isStreaming, "the follow-up is held before completion")

        XCTAssertEqual(notifications, 1, "the decision reports activity before the held follow-up ends")
        mock.release()
        await fulfillment(of: [followUpEnded])
        await chat.engine.finished()
        XCTAssertFalse(chat.isStreaming)
        XCTAssertEqual(notifications, 2, "the distinct completed follow-up reports one more activity")
    }

    /// A plain chat turn mutates nothing, but it is still work on the target —
    /// the badge is derived from conversation activity, so the hook must fire.
    func testFinishedTurnNotifiesTargetActivity() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(eventSequence: [[.sessionID("s1"), .text("reply"), .done]])
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: mock)
        var notifications = 0
        chat.onTargetActivity = { notifications += 1 }

        chat.inputText = "what now?"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        XCTAssertEqual(notifications, 1)
    }

    // MARK: - target_id addressing (act on the task's tree, not just the task)

    private func makeChild(
        _ manager: DatabaseManager, parent: Target, text: String = "child task"
    ) throws -> Target {
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: text,
                                     periodStart: parent.periodStart, periodEnd: parent.periodEnd,
                                     parentId: parent.id)
        }
        return try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
    }

    func testApproveAppliesAddressedActionToChild() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let child = try makeChild(manager, parent: target)
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager)

        let action = ProposedAction(type: .addSubItem, reason: "fill checklist",
                                    text: "step 1", targetId: child.id)
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.finished()

        let childAfter = try XCTUnwrap(fetchTarget(manager, id: child.id))
        XCTAssertTrue(childAfter.decodedSubItems.contains { $0.text == "step 1" })
        let currentAfter = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertTrue(currentAfter.decodedSubItems.isEmpty)
        // The applied summary (echoed into the follow-up) names the addressed task.
        guard case .applied(let summary) = chat.actionCards.first?.state else {
            return XCTFail("expected .applied, got \(String(describing: chat.actionCards.first?.state))")
        }
        XCTAssertTrue(summary.contains("#\(child.id)"), "summary should name the addressed task: \(summary)")
    }

    func testApproveAppliesAddressedActionToAncestor() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let root = try makeTarget(manager, intent: "x")
        let current = try makeChild(manager, parent: root)
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: current, vm: vm, manager: manager)

        let action = ProposedAction(type: .updateStatus, reason: "parent done",
                                    status: "done", targetId: root.id)
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.finished()

        let rootAfter = try XCTUnwrap(fetchTarget(manager, id: root.id))
        XCTAssertEqual(rootAfter.status, "done")
    }

    func testApproveRejectsSiblingAddress() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let root = try makeTarget(manager, intent: "x")
        let current = try makeChild(manager, parent: root)
        let sibling = try makeChild(manager, parent: root, text: "sibling task")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: current, vm: vm, manager: manager)

        let action = ProposedAction(type: .addSubItem, reason: "sneak",
                                    text: "nope", targetId: sibling.id)
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.finished()

        if case .failed = chat.actionCards.first?.state {} else {
            XCTFail("expected .failed, got \(String(describing: chat.actionCards.first?.state))")
        }
        let siblingAfter = try XCTUnwrap(fetchTarget(manager, id: sibling.id))
        XCTAssertTrue(siblingAfter.decodedSubItems.isEmpty)
        XCTAssertTrue(chat.messages.contains { $0.role == .system && $0.text.contains("Action FAILED") })
    }

    func testApproveRejectsUnknownAddress() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager)

        let action = ProposedAction(type: .updateStatus, reason: "ghost",
                                    status: "done", targetId: 9999)
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.finished()

        if case .failed = chat.actionCards.first?.state {} else {
            XCTFail("expected .failed, got \(String(describing: chat.actionCards.first?.state))")
        }
    }

    func testCreateChildUnderAddressedChildMakesGrandchild() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let child = try makeChild(manager, parent: target)
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager)

        let action = ProposedAction(type: .createChildTarget, reason: "deeper",
                                    text: "grandchild", targetId: child.id)
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        await chat.engine.finished()

        let grandchildren = try await manager.dbPool.read { db in
            try Target.fetchAll(db, sql: "SELECT * FROM targets WHERE parent_id = ?", arguments: [child.id])
        }
        XCTAssertEqual(grandchildren.count, 1)
        XCTAssertEqual(grandchildren.first?.text, "grandchild")
    }

    func testApproveAllAppliesAddressedBatchAcrossChildren() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let childA = try makeChild(manager, parent: target, text: "child A")
        let childB = try makeChild(manager, parent: target, text: "child B")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let chat = try makeChat(target: target, vm: vm, manager: manager)

        let msgID = UUID()
        chat.actionCards = [
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r",
                                                    text: "A step", targetId: childA.id),
                             state: .pending),
            TargetActionCard(messageID: msgID,
                             action: ProposedAction(type: .addSubItem, reason: "r",
                                                    text: "B step", targetId: childB.id),
                             state: .pending)
        ]
        await chat.approveAll()
        await chat.engine.finished()

        let aAfter = try XCTUnwrap(fetchTarget(manager, id: childA.id))
        let bAfter = try XCTUnwrap(fetchTarget(manager, id: childB.id))
        XCTAssertTrue(aAfter.decodedSubItems.contains { $0.text == "A step" })
        XCTAssertTrue(bAfter.decodedSubItems.contains { $0.text == "B step" })
    }

    func testSystemPromptIncludesTaskTreeAndAddressingContract() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try await manager.dbPool.write { db in try TestDatabase.insertWorkspace(db) }
        let root = try makeTarget(manager, intent: "big goal")
        let current = try makeChild(manager, parent: root, text: "current task")
        let child = try makeChild(manager, parent: current, text: "leaf task")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        await vm.addSubItem(child, text: "leaf item")

        let prompt = TargetChatViewModel.buildSystemPrompt(target: current, dbPool: manager.dbPool)
        XCTAssertTrue(prompt.contains("=== TASK TREE ==="))
        XCTAssertTrue(prompt.contains("#\(root.id)"))
        XCTAssertTrue(prompt.contains("#\(child.id)"))
        XCTAssertTrue(prompt.contains("leaf item"))
        XCTAssertTrue(prompt.contains("target_id"))
    }

    func testSystemPromptOmitsTaskTreeForLoneTask() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try manager.dbPool.write { db in try TestDatabase.insertWorkspace(db) }
        let target = try makeTarget(manager, intent: "x")

        let prompt = TargetChatViewModel.buildSystemPrompt(target: target, dbPool: manager.dbPool)
        XCTAssertFalse(prompt.contains("=== TASK TREE ==="))
    }

    // MARK: - Persona skills (assistant surface)

    /// Writes the given skill files into a fresh temp dir and returns the dir.
    private func makeSkillsDir(_ files: [String: String]) throws -> String {
        let dir = NSTemporaryDirectory() + "skills_\(UUID().uuidString)"
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        for (name, content) in files {
            try Data(content.utf8).write(to: URL(fileURLWithPath: dir + "/" + name))
        }
        addTeardownBlock { try? FileManager.default.removeItem(atPath: dir) }
        return dir
    }

    func testSkillsBlockListsEveryEnabledSkill() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "ship it")
        let dir = try makeSkillsDir([
            "target-breakdown.md": """
                ---
                description: Decompose a target into sub-targets.
                ---
                Body.
                """,
            "thread-untangle.md": """
                ---
                description: Reconstruct who asked what in a tangled thread.
                ---
                Body.
                """
        ])

        let prompt = TargetChatViewModel.buildSystemPrompt(
            target: target, dbPool: manager.dbPool, skillsDir: dir)

        XCTAssertTrue(prompt.contains("=== AVAILABLE SKILLS ==="))
        XCTAssertTrue(prompt.contains("target-breakdown — Decompose a target into sub-targets."))
        XCTAssertTrue(prompt.contains("thread-untangle — Reconstruct who asked what in a tangled thread."))
        XCTAssertTrue(prompt.contains("load_skill"))
    }

    func testSkillsBlockAbsentWhenNoSkillsExist() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "ship it")
        let empty = try makeSkillsDir([:])

        let withEmptyDir = TargetChatViewModel.buildSystemPrompt(
            target: target, dbPool: manager.dbPool, skillsDir: empty)
        let withNoDir = TargetChatViewModel.buildSystemPrompt(
            target: target, dbPool: manager.dbPool, skillsDir: nil)

        XCTAssertFalse(withEmptyDir.contains("AVAILABLE SKILLS"))
        XCTAssertEqual(withEmptyDir, withNoDir, "no skills must leave the prompt byte-identical")
    }

    // MARK: - Agent actions (AGENT-04): the target chat is an action surface

    func testSystemPromptCarriesAgentActionsContractForTargetSurface() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        try manager.dbPool.write { db in try TestDatabase.insertWorkspace(db) }
        let target = try makeTarget(manager, intent: "x")
        let prompt = TargetChatViewModel.buildSystemPrompt(target: target, dbPool: manager.dbPool)
        XCTAssertTrue(prompt.contains("=== AGENT ACTIONS ==="))
        XCTAssertTrue(prompt.contains("create_jira_issue"))
        XCTAssertTrue(prompt.contains("Anything else the owner asks for — another task, a Jira or Linear issue, a Slack "
                                      + "message, a track or an idea — goes through the write tools above"),
                      "TGT-BRIEF-01 axis 3 lifted (ask #2094): other work items through a card, the block grammar kept")
        XCTAssertTrue(prompt.contains("=== TASK ACTIONS ==="), "the block grammar is unchanged")
        let ollama = TargetChatViewModel.buildSystemPrompt(target: target, dbPool: manager.dbPool, toolsAvailable: false)
        XCTAssertFalse(ollama.contains("=== AGENT ACTIONS ==="))
    }

    func testSendPassesTargetToolModeWithContext() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        chat.inputText = "make a ticket"
        chat.send()
        await chat.engine.finished()
        await untilObserved { !chat.isStreaming }

        let firstToolMode = try XCTUnwrap(mock.toolModes.first)
        let mode = try XCTUnwrap(firstToolMode)
        XCTAssertEqual(mode.surface, "target")
        XCTAssertEqual(mode.contextType, "target")
        XCTAssertEqual(mode.contextID, String(target.id))
        XCTAssertEqual(chat.messages.last?.turnID, mode.turnID)
        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        XCTAssertEqual(persisted.last?.turnID, mode.turnID)
    }

    /// C1, target-chat half: the chat-mode MCP subprocess inserts the proposal
    /// on its own connection, so the turn boundary has to refetch.
    func testStreamEndSurfacesProposalsWrittenBySubprocess() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        // The stream ends only once the test released it: the turn's rows are
        // written off the main thread (board #670), so the proposal goes in
        // while the turn is still running.
        let mock = MockClaudeService(events: [.text("ok")], thenAwaitsRelease: true)
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        let convID = try XCTUnwrap(fetchConversationID(manager, targetID: target.id))
        // An earlier row through the app's own pool proves the observation is live.
        try TestDatabase.insertAgentActionSync(manager.dbPool, conversationID: convID, turnID: "earlier")
        await untilObserved { !chat.actionFeed.rows.isEmpty }
        XCTAssertEqual(chat.actionFeed.rows.count, 1)

        chat.inputText = "file a ticket"
        chat.send()
        await chat.engine.finished()
        let turnID = try XCTUnwrap(chat.messages.last?.turnID)
        // Like the subprocess, it waits for the write lock: the app's own pool may be writing the turn's rows.
        var config = Configuration()
        config.busyMode = .timeout(30)
        let otherPool = try DatabasePool(path: path, configuration: config)
        try TestDatabase.insertAgentActionSync(otherPool, conversationID: convID, turnID: turnID)
        mock.release()
        await untilObserved { !chat.isStreaming }

        XCTAssertEqual(chat.actionFeed.cards(forTurn: turnID).count, 1,
                       "finishStream must refetch — the observation never sees the subprocess's insert")
    }

    /// `toolsAvailable` is injected per-VM at init (not re-read from
    /// config.yaml on every turn), so a no-tools session — Ollama in
    /// production — deterministically sends no tool mode and never
    /// advertises the AGENT ACTIONS contract, regardless of the developer's
    /// local config.
    func testOllamaTargetChatSendsNoToolModeAndNoAgentActionsContract() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock, toolsAvailable: false)
        chat.inputText = "make a ticket"
        chat.send()
        await chat.engine.finished()
        await untilObserved { !chat.isStreaming }

        XCTAssertEqual(mock.toolModes, [nil])
        let firstSystemPrompt = try XCTUnwrap(mock.systemPrompts.first)
        let prompt = try XCTUnwrap(firstSystemPrompt)
        XCTAssertFalse(prompt.contains("=== AGENT ACTIONS ==="))
        // I5: the TOOLS section must not promise read tools this session lacks.
        XCTAssertFalse(prompt.contains("list_messages"))
        XCTAssertFalse(prompt.contains("already connected"))
        XCTAssertTrue(prompt.contains("No tools are connected"))
    }

    // MARK: - Shared embedded chat component

    /// A turn waiting for a free slot is a turn under way: the brief center
    /// and the tab chip read `isStreaming` as "busy", never as "nothing sent".
    func testATurnWaitingForASlotCountsAsBusy() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let ai = MockClaudeService(events: [], thenHangs: true)
        let center = EmbeddedChatCenter(gate: EmbeddedStreamGate(limit: 1)) { spec, gate in
            makeSurfaceEngine(spec, dbPool: manager.dbPool, ai: ai, gate: gate)
        }
        let busyConv = try await manager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "other", contextType: "target", contextID: String(target.id)).id
        }
        let other = TargetChatViewModel(target: target, viewModel: vm, dbManager: manager,
                                        conversationID: busyConv, center: center)
        other.inputText = "takes the slot"
        other.send()
        await other.engine.finished()

        let conv = try await manager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "Task", contextType: "target", contextID: String(target.id)).id
        }
        let chat = TargetChatViewModel(target: target, viewModel: vm, dbManager: manager,
                                       conversationID: conv, center: center)
        chat.inputText = "waits"
        chat.send()
        await chat.engine.finished()
        XCTAssertTrue(chat.engine.isQueued)
        XCTAssertTrue(chat.isStreaming)
        XCTAssertEqual(chat.inputText, "", "the queued text left the composer")
        chat.cancelStream()
        await chat.engine.finished()
        XCTAssertEqual(chat.inputText, "waits", "Stop on a queued turn puts the text back")
        XCTAssertFalse(chat.isStreaming)
        other.cancelStream()
        await other.engine.finished()
    }

    /// A decision taken mid-turn on a task deleted before the turn ends
    /// starts no turn about it (the old `flushQueuedFollowUps` guard).
    func testAFollowUpQueuedBeforeTheTaskIsDeletedNeverRuns() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("reply")], thenAwaitsRelease: true)
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        let card = TargetActionCard(messageID: UUID(),
                                    action: ProposedAction(type: .addSubItem, reason: "r", text: "step"),
                                    state: .pending)
        chat.actionCards = [card]

        chat.inputText = "go"
        chat.send()
        await chat.engine.finished()
        await chat.approve(card)
        await chat.engine.finished()
        try await manager.dbPool.write { db in try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [target.id]) }
        mock.release()
        try await waitForStreamEnd(chat)

        XCTAssertEqual(mock.prompts.count, 1, "no AI turn about a task that no longer exists")
        XCTAssertTrue(chat.targetGone)
    }

    /// The cards a real turn surfaces name the reply row the tab renders them
    /// under.
    func testCardsFromATurnAttachToItsReplyRow() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let reply = """
        Here is a step.
        ```watchtower-action
        { "type": "add_sub_item", "text": "write the note", "reason": "r" }
        ```
        """
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService(events: [.text(reply), .done]))
        chat.inputText = "plan it"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        let replyRow = try XCTUnwrap(chat.engine.messages.last { $0.message.isAssistant })
        XCTAssertEqual(chat.actionCards.map(\.messageID), [UUID(chatRowID: replyRow.id)])
        XCTAssertEqual(replyRow.message.text, "Here is a step.")
    }

    /// TGT-BRIEF-01/03: a run that fails after streaming an execute-mode
    /// block applies nothing and surfaces no card.
    func testAFailedRunNeverAppliesTheBlockItStreamed() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let block = """
        ```watchtower-action
        { "type": "update_status", "status": "done", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService(events: [.text(block)], thenError: StubStreamError()))
        chat.inputText = "mark it done"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        XCTAssertEqual(try XCTUnwrap(fetchTargetRow(manager, id: target.id)).status, "todo")
        XCTAssertTrue(chat.actionCards.isEmpty)
        XCTAssertEqual(chat.engine.messages.last?.message.status, "error")
    }

    private func addSubItemReply(reason: String) -> [StreamEvent] {
        let reply = """
        Added it.
        ```watchtower-action
        { "type": "add_sub_item", "text": "draft reply", "mode": "execute", "reason": "\(reason)" }
        ```
        """
        return [.sessionID("s1"), .text(reply), .done]
    }

    private func failReplySaves(_ manager: DatabaseManager) async throws {
        try await manager.dbPool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_reply_save BEFORE UPDATE ON chat_messages
                WHEN NEW.role = 'assistant' AND NEW.status = 'complete'
                BEGIN SELECT RAISE(ABORT, 'disk full'); END
                """)
        }
    }

    private func draftReplyCount(_ manager: DatabaseManager, _ target: Target) throws -> Int {
        try XCTUnwrap(fetchTargetRow(manager, id: target.id)).decodedSubItems.filter { $0.text == "draft reply" }.count
    }

    /// An execute-mode write landed but the reply row could not be saved: the
    /// error names what was already applied. The owner leaves the tab and
    /// comes back (a new VM over the center's engine), presses Retry, and the
    /// model proposes the same change in other words: it is not applied twice.
    func testRetryAfterAnUnsavedReplyDoesNotReapplyItsActions() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(eventSequence: [
            addSubItemReply(reason: "owner instructed"),
            addSubItemReply(reason: "as the owner asked")
        ])
        let center = EmbeddedChatCenter { spec, gate in
            makeSurfaceEngine(spec, dbPool: manager.dbPool, ai: mock, gate: gate)
        }
        let conv = try await manager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "Task", contextType: "target", contextID: String(target.id)).id
        }
        let chat = TargetChatViewModel(target: target, viewModel: vm, dbManager: manager,
                                       conversationID: conv, center: center)
        try await failReplySaves(manager)

        chat.inputText = "add the step"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        let message = try XCTUnwrap(chat.errorMessage)
        XCTAssertTrue(message.contains("Already applied: added sub-item \"draft reply\""), message)
        XCTAssertEqual(try draftReplyCount(manager, target), 1)
        chat.stop()
        await chat.engine.finished()

        try await manager.dbPool.write { db in try db.execute(sql: "DROP TRIGGER fail_reply_save") }
        let back = TargetChatViewModel(target: target, viewModel: vm, dbManager: manager,
                                       conversationID: conv, center: center)
        XCTAssertTrue(back.engine === chat.engine, "the center keeps the engine across the tab")
        XCTAssertTrue(back.engine.canRetry)
        back.engine.retry()
        await back.engine.finished()
        try await waitForStreamEnd(back)

        XCTAssertNil(back.errorMessage)
        XCTAssertEqual(mock.prompts.count, 2)
        XCTAssertTrue(mock.prompts[1].contains("already applied these changes"), mock.prompts[1])
        XCTAssertTrue(mock.prompts[1].contains("added sub-item \"draft reply\""))
        XCTAssertEqual(try draftReplyCount(manager, target), 1, "Retry wrote the change a second time")
        XCTAssertEqual(back.actionCards.last?.state, .applied("already applied before the retry"))
        XCTAssertEqual(back.engine.messages.last { $0.message.role == "assistant" }?.message.status, "complete")
        back.stop()
        await back.engine.finished()
    }

    /// Only Retry skips: a new owner message after the failed turn is a turn
    /// of its own, and the same change asked for again is applied.
    func testANewMessageAfterAnUnsavedReplyAppliesItsActions() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(eventSequence: [addSubItemReply(reason: "r"), addSubItemReply(reason: "r")])
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        try await failReplySaves(manager)

        chat.inputText = "add the step"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)
        XCTAssertNotNil(chat.errorMessage)

        try await manager.dbPool.write { db in try db.execute(sql: "DROP TRIGGER fail_reply_save") }
        chat.errorMessage = nil
        chat.inputText = "add it once more"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        XCTAssertFalse(mock.prompts[1].contains("already applied these changes"), mock.prompts[1])
        XCTAssertEqual(try draftReplyCount(manager, target), 2)
        XCTAssertEqual(chat.actionCards.last?.state, .applied("added sub-item \"draft reply\""))
    }

    /// A reply that is only a malformed block keeps its warning (TGT-BRIEF-03:
    /// surfaced as an error and skipped) and is a completed turn.
    func testAReplyOfOnlyAMalformedBlockKeepsItsWarning() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let reply = """
        ```watchtower-action
        { "type": "update_status", "mode": "execute", "reason": "owner instructed" }
        ```
        """
        let chat = try makeChat(target: target, vm: vm, manager: manager,
                                aiService: MockClaudeService(events: [.text(reply), .done]))
        chat.inputText = "mark it done"
        chat.send()
        await chat.engine.finished()
        try await waitForStreamEnd(chat)

        let persisted = try fetchPersistedMessages(manager, targetID: target.id)
        XCTAssertEqual(persisted.first { $0.role == "assistant" }?.text, "(invalid action proposal)")
        XCTAssertEqual(persisted.first { $0.role == "assistant" }?.status, "complete")
        XCTAssertTrue(persisted.contains { $0.role == "system" && $0.text.contains("Invalid action proposal") })
        XCTAssertNil(chat.errorMessage)
    }

    /// A turn whose only output was registry proposals (written by the MCP
    /// subprocess) is a completed turn that points at them — not an error.
    func testARegistryOnlyReplyCompletesAndPointsAtItsProposals() async throws {
        let reply = try await registryOnlyReply(status: "pending")
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(reply.text, "Proposed 1 change(s) — approve or reject them below.")
    }

    /// A pre-approved registry tool that ran is named as done, not as a
    /// proposal.
    func testARegistryOnlyReplyNamesAnAppliedTool() async throws {
        let reply = try await registryOnlyReply(status: "applied")
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(reply.text, "Done: create_target (r).")
    }

    /// A registry tool that failed is named as failed.
    func testARegistryOnlyReplyNamesAFailedTool() async throws {
        let reply = try await registryOnlyReply(status: "failed", error: "jira refused")
        XCTAssertEqual(reply.status, "complete")
        XCTAssertEqual(reply.text, "Failed: create_target (jira refused).")
    }

    /// One target turn whose only output is a registry receipt in `status`.
    private func registryOnlyReply(status: String, error: String = "") async throws -> ChatMessageRecord {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [], thenAwaitsRelease: true)
        let chat = try makeChat(target: target, vm: vm, manager: manager, aiService: mock)
        let convID = try XCTUnwrap(fetchConversationID(manager, targetID: target.id))
        chat.inputText = "file a ticket"
        chat.send()
        await chat.engine.finished()
        let turnID = try XCTUnwrap(chat.messages.last?.turnID)
        let otherPool = try DatabasePool(path: path)
        _ = try await otherPool.write { db in
            try TestDatabase.insertAgentAction(db, conversationID: convID, turnID: turnID, status: status, error: error)
        }
        mock.release()
        try await waitForStreamEnd(chat)
        XCTAssertNil(chat.errorMessage)
        return try XCTUnwrap(chat.engine.messages.last { $0.message.isAssistant }?.message)
    }
}

extension TargetChatViewModelTests {
    /// The capability rows the chat surfaces read say every table provider
    /// runs the tools, and a catalog not read yet offers none. Whether the
    /// target and editor chats open them on Ollama is AGENT-04's (draft-only
    /// there today, pending the owner), not this table's.
    func testToolsAvailableFromCapabilities() {
        ProviderCatalogFixture.seedShared()
        let catalog = AIModelCatalog.shared
        for id in ["claude", "codex", "ollama"] {
            XCTAssertTrue(catalog.capabilities(for: id).hasTools, id)
        }
        XCTAssertFalse(catalog.capabilities(for: "gemini").hasTools, "an unknown provider has no tools")
        XCTAssertFalse(AIModelCatalog().capabilities(for: "claude").hasTools, "a catalog not read yet offers nothing")
        XCTAssertFalse(AutomationEditorChatSurface.toolsAvailable(provider: "ollama"), "AGENT-04: draft-only on a local server")
        XCTAssertTrue(AutomationEditorChatSurface.toolsAvailable(provider: "codex"))
        XCTAssertTrue(catalog.isLocalServer("ollama"))
        XCTAssertFalse(catalog.isLocalServer("claude"))
        XCTAssertFalse(AIModelCatalog().isKnownCLI("claude"), "a catalog not read yet: draft-only (AGENT-04 fails closed)")
    }
}

extension TargetChatViewModelTests {
    /// AGENT-04 before and after the catalog's first read: a target chat
    /// opened before it is draft-only, then gets tools on claude and codex
    /// once the read lands and stays draft-only on ollama (a local server).
    func testToolAccessDecidedAgainWhenTheCatalogLoads() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        defer { ProviderCatalogFixture.seedShared() }
        for (provider, tools) in [("claude", true), ("codex", true), ("ollama", false)] {
            AIModelCatalog.shared.replaceProviders([])
            let conv = try manager.dbPool.write { db in
                try ChatConversationQueries.create(db, title: provider, contextType: "target", contextID: String(target.id)).id
            }
            let chat = TargetChatViewModel(target: target, viewModel: vm, dbManager: manager,
                                           conversationID: conv) { provider }
            XCTAssertFalse(chat.toolsAvailable, "\(provider): draft-only before the catalog is read")
            XCTAssertEqual(chat.engine.spec.toolAccess, .draftOnly)

            ProviderCatalogFixture.seedShared() // the read lands and is announced
            XCTAssertEqual(chat.toolsAvailable, tools, provider)
            XCTAssertEqual(chat.engine.spec.toolAccess, tools ? .actions(surface: "target") : .draftOnly, provider)
            chat.stop()
        }
    }
}

extension TargetChatViewModelTests {
    /// The catalog's read lands while a turn runs: that turn finishes as it
    /// started (draft-only) and the next one carries the tools. A read of
    /// another catalog instance changes nothing, and after `stop()` the chat
    /// no longer listens.
    func testCatalogReadDuringATurnAppliesToTheNextTurn() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "x")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        defer { ProviderCatalogFixture.seedShared() }
        AIModelCatalog.shared.replaceProviders([])
        let mock = MockClaudeService(eventSequence: [[.text("one"), .done], [.text("two"), .done]], thenAwaitsRelease: true)
        let conv = try await manager.dbPool.write { db in
            try ChatConversationQueries.create(db, title: "Task", contextType: "target", contextID: String(target.id)).id
        }
        let chat = TargetChatViewModel(target: target, viewModel: vm, dbManager: manager,
                                       conversationID: conv, aiService: mock) { "claude" }

        // Another catalog's read is not the app's: no change.
        AIModelCatalog(providers: []).replaceProviders(ProviderCatalogFixture.providers())
        XCTAssertFalse(chat.toolsAvailable)

        chat.inputText = "first"
        chat.send()
        await mock.untilCalls(1)
        let started = mock.toolModes.count == 1
        XCTAssertTrue(started)
        XCTAssertTrue(chat.isStreaming)
        ProviderCatalogFixture.seedShared() // the read lands mid-turn
        XCTAssertTrue(chat.toolsAvailable)
        XCTAssertTrue(chat.isStreaming, "the running turn is not touched")
        mock.release()
        await chat.engine.finished()
        await untilObserved { !chat.isStreaming }
        let idle = !chat.isStreaming
        XCTAssertTrue(idle)
        XCTAssertNil(chat.errorMessage)
        XCTAssertNil(mock.toolModes[0], "the first turn ran draft-only")

        chat.inputText = "second"
        chat.send()
        await mock.untilCalls(2)
        let second = mock.toolModes.count == 2
        XCTAssertTrue(second, "the second turn reached the provider")
        XCTAssertNotNil(mock.toolModes.count == 2 ? mock.toolModes[1] : nil, "the next turn carries the tools")
        await chat.engine.finished()

        chat.stop()
        AIModelCatalog.shared.replaceProviders([])
        XCTAssertTrue(chat.toolsAvailable, "a stopped chat no longer listens")
    }

    /// The launch reads the catalog only after the CLI store sync, so the
    /// read runs the binary the store now holds.
    func testLaunchReadsTheCatalogAfterTheCLIStoreSync() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let url = root.appendingPathComponent("Sources/App/AppState.swift")
        let source = try String(contentsOf: url, encoding: .utf8)
        let launch = try XCTUnwrap(source.range(of: "launchTask = Task {"))
        let sync = try XCTUnwrap(source.range(of: "await syncCLIBinaryStore()", range: launch.upperBound..<source.endIndex))
        let read = try XCTUnwrap(source.range(of: "loadModelCatalogAtLaunch()", range: launch.upperBound..<source.endIndex))
        XCTAssertLessThan(sync.lowerBound, read.lowerBound)
    }
}
