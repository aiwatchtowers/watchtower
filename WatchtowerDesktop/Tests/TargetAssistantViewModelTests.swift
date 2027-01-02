import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The assistant tab container of one target: the tab list, the active tab, and
/// the per-tab chat view models it keeps alive across switches.
@MainActor
final class TargetAssistantViewModelTests: XCTestCase {
    // MARK: - Fixtures

    private func makeManager() throws -> (DatabaseManager, String) {
        try TestDatabase.createDatabaseManager()
    }

    private func makeTarget(_ manager: DatabaseManager, text: String = "ship feature") throws -> Target {
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: text, intent: "x",
                                     periodStart: "2026-06-01", periodEnd: "2026-06-30")
        }
        return try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
    }

    /// A container whose first tab, when it needs one, has been written
    /// (board #670: the first tab's row awaits the writer).
    private func makeContainer(
        _ manager: DatabaseManager,
        target: Target,
        aiService: @escaping @autoclosure () -> any AIServiceProtocol = MockClaudeService()
    ) async -> TargetAssistantViewModel {
        let targets = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let assistant = TargetAssistantViewModel(
            target: target,
            viewModel: targets,
            dbManager: manager
        ) { conversationID in
            TargetChatViewModel(
                target: target, viewModel: targets, dbManager: manager,
                conversationID: conversationID, aiService: aiService()
            )
        }
        _ = await assistant.readyChat()
        return assistant
    }

    private func conversationRows(_ manager: DatabaseManager, target: Target) throws -> [ChatConversation] {
        try manager.dbPool.read { db in
            try ChatConversationQueries.fetchAllByContext(db, type: "target", id: String(target.id))
        }
    }

    private func waitForStreamEnd(_ chat: TargetChatViewModel) async throws {
        await untilObserved { !chat.isStreaming }
    }

    // MARK: - Opening

    /// A target chatted with for the first time gets exactly one tab, created
    /// lazily right here — the pre-tabs behaviour.
    func testFirstOpenCreatesASingleTab() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)

        let assistant = await makeContainer(manager, target: target)

        XCTAssertEqual(assistant.conversations.count, 1)
        XCTAssertEqual(assistant.activeConversationID, assistant.conversations.first?.id)
        XCTAssertNotNil(assistant.activeChat)
        XCTAssertEqual(try conversationRows(manager, target: target).count, 1)
        XCTAssertNil(assistant.errorMessage)
    }

    /// A target that already had the single pre-tabs conversation must adopt it
    /// as tab #1 rather than starting a second, empty thread beside it.
    func testAdoptsTheExistingConversationInsteadOfCreatingOne() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let existing = try await manager.dbPool.write { db in
            try ChatConversationQueries.create(
                db, title: "Task: ship feature", contextType: "target", contextID: String(target.id)
            )
        }
        _ = try await manager.dbPool.write { db in
            try ChatMessageQueries.insert(db, conversationID: existing.id, role: "user", text: "hello")
        }

        let assistant = await makeContainer(manager, target: target)

        XCTAssertEqual(assistant.conversations.map(\.id), [existing.id])
        XCTAssertEqual(assistant.activeConversationID, existing.id)
        XCTAssertEqual(assistant.activeChat?.messages.count, 1)
        XCTAssertEqual(try conversationRows(manager, target: target).count, 1)
    }

    /// With several tabs the container opens on the one the user last worked in
    /// — the row the pre-tabs `fetchByContext` would have returned.
    func testOpensOnTheMostRecentlyUsedTab() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let first = try await manager.dbPool.write { db in
            try ChatConversationQueries.create(
                db, title: "one", contextType: "target", contextID: String(target.id)
            )
        }
        let second = try await manager.dbPool.write { db in
            try ChatConversationQueries.create(
                db, title: "two", contextType: "target", contextID: String(target.id)
            )
        }
        // Make the older tab the most recently touched one.
        try await manager.dbPool.write { db in try ChatConversationQueries.touch(db, id: first.id) }

        let assistant = await makeContainer(manager, target: target)

        XCTAssertEqual(assistant.conversations.map(\.id), [first.id, second.id],
                       "tab order stays creation order")
        XCTAssertEqual(assistant.activeConversationID, first.id)
    }

    // MARK: - Create / switch

    func testNewConversationOpensAndActivatesAnotherTab() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let firstID = try XCTUnwrap(assistant.activeConversationID)

        let created = await assistant.newConversation()
        let newID = try XCTUnwrap(created)

        XCTAssertEqual(assistant.conversations.map(\.id), [firstID, newID])
        XCTAssertEqual(assistant.activeConversationID, newID)
        XCTAssertEqual(assistant.conversations.last?.title, TargetAssistantViewModel.newChatTitle)
        XCTAssertEqual(try conversationRows(manager, target: target).count, 2)
    }

    /// Switching tabs must hand back the SAME view model, never a fresh one —
    /// that is what lets a turn keep running in the tab you left.
    func testSwitchingTabsKeepsTheSameChatViewModels() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let firstID = try XCTUnwrap(assistant.activeConversationID)
        let firstChat = try XCTUnwrap(assistant.activeChat)

        let created = await assistant.newConversation()
        let secondID = try XCTUnwrap(created)
        let secondChat = try XCTUnwrap(assistant.activeChat)
        XCTAssertFalse(firstChat === secondChat)

        assistant.select(firstID)
        XCTAssertTrue(assistant.activeChat === firstChat)
        assistant.select(secondID)
        XCTAssertTrue(assistant.activeChat === secondChat)
    }

    func testSelectingAnUnknownConversationIsIgnored() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let activeID = assistant.activeConversationID

        assistant.select(9_999)

        XCTAssertEqual(assistant.activeConversationID, activeID)
    }

    // MARK: - Rename

    func testRenameUpdatesTheTabAndTheRow() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let id = try XCTUnwrap(assistant.activeConversationID)

        await assistant.rename(id, to: "  Rollout plan  ")

        XCTAssertEqual(assistant.conversations.first?.title, "Rollout plan")
        let stored = try await manager.dbPool.read { db in try ChatConversationQueries.fetchByID(db, id: id) }
        XCTAssertEqual(stored?.title, "Rollout plan")
    }

    func testRenameToBlankIsIgnored() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let id = try XCTUnwrap(assistant.activeConversationID)
        let before = assistant.conversations.first?.title

        await assistant.rename(id, to: "   ")

        XCTAssertEqual(assistant.conversations.first?.title, before)
    }

    // MARK: - Close

    func testCloseDeletesTheConversationAndItsMessages() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let firstID = try XCTUnwrap(assistant.activeConversationID)
        let created = await assistant.newConversation()
        let secondID = try XCTUnwrap(created)
        _ = try await manager.dbPool.write { db in
            try ChatMessageQueries.insert(db, conversationID: secondID, role: "user", text: "hi")
        }

        await assistant.close(secondID)

        XCTAssertEqual(assistant.conversations.map(\.id), [firstID])
        XCTAssertEqual(assistant.activeConversationID, firstID)
        XCTAssertNotNil(assistant.activeChat)
        XCTAssertNil(assistant.loadedChat(secondID))
        let rows = try conversationRows(manager, target: target)
        XCTAssertEqual(rows.map(\.id), [firstID])
        let messages = try await manager.dbPool.read { db in
            try ChatMessageQueries.fetchByConversation(db, conversationID: secondID)
        }
        XCTAssertTrue(messages.isEmpty, "closing a tab must not leave orphaned messages")
    }

    /// Closing a tab that is not the active one leaves the selection alone.
    func testClosingABackgroundTabKeepsTheActiveOne() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let firstID = try XCTUnwrap(assistant.activeConversationID)
        let created = await assistant.newConversation()
        let secondID = try XCTUnwrap(created)
        let secondChat = try XCTUnwrap(assistant.activeChat)

        await assistant.close(firstID)

        XCTAssertEqual(assistant.conversations.map(\.id), [secondID])
        XCTAssertEqual(assistant.activeConversationID, secondID)
        XCTAssertTrue(assistant.activeChat === secondChat)
    }

    /// A target always keeps one assistant thread — the last tab has no Close.
    func testLastTabCannotBeClosed() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let onlyID = try XCTUnwrap(assistant.activeConversationID)

        await assistant.close(onlyID)

        XCTAssertEqual(assistant.conversations.map(\.id), [onlyID])
        XCTAssertEqual(assistant.activeConversationID, onlyID)
        XCTAssertEqual(try conversationRows(manager, target: target).count, 1)
    }

    // MARK: - Chat activity (the next-step badge's input)

    /// The production chain behind the staleness badge: opening the Assistant tab
    /// creates a conversation row, and that alone must NOT read as activity —
    /// otherwise every first visit lights "context changed since this step" on a
    /// target nobody has chatted with. A real turn does.
    func testOpeningATabIsNotActivityButASentTurnIs() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)

        let assistant = await makeContainer(manager, target: target)
        XCTAssertEqual(assistant.conversations.count, 1, "the tab row exists")
        var activity = try await manager.dbPool.read { db in
            try ChatConversationQueries.latestTurnActivity(db, type: "target", id: String(target.id))
        }
        XCTAssertNil(activity, "opening a tab is not work on the target")

        _ = await assistant.newConversation()
        activity = try await manager.dbPool.read { db in
            try ChatConversationQueries.latestTurnActivity(db, type: "target", id: String(target.id))
        }
        XCTAssertNil(activity, "neither is opening another one")

        let chat = try XCTUnwrap(assistant.activeChat)
        chat.inputText = "what is left here?"
        chat.send()
        await chat.engine.started()

        activity = try await manager.dbPool.read { db in
            try ChatConversationQueries.latestTurnActivity(db, type: "target", id: String(target.id))
        }
        XCTAssertNotNil(activity, "a user turn is activity even before any reply lands")
    }

    // MARK: - Failed reads

    /// A read that fails is "unknown", not "this target has no chats": falling
    /// through to the create would open a duplicate tab beside the existing ones.
    /// The chat table is dropped here so the list read throws.
    func testAFailedTabListReadNeverOpensAReplacementTab() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        try await manager.dbPool.write { db in try db.execute(sql: "DROP TABLE chat_conversations") }

        let assistant = await makeContainer(manager, target: target)

        XCTAssertTrue(assistant.conversations.isEmpty)
        XCTAssertNil(assistant.activeChat)
        XCTAssertNil(assistant.activeConversationID)
        let message = try XCTUnwrap(assistant.errorMessage)
        XCTAssertTrue(message.hasPrefix("Failed to load chats"),
                      "the load must report the read, not a follow-up write: \(message)")
    }

    // MARK: - Background streaming

    /// The whole point of the container owning the VMs: a turn started in one
    /// tab keeps running — and lands its reply — while the user reads another.
    func testStreamInABackgroundTabKeepsRunningAcrossASwitch() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(
            manager, target: target,
            aiService: MockClaudeService(events: [.sessionID("s1"), .text("background reply"), .done])
        )
        let firstID = try XCTUnwrap(assistant.activeConversationID)
        let created = await assistant.newConversation()
        let workingID = try XCTUnwrap(created)
        let workingChat = try XCTUnwrap(assistant.activeChat)

        workingChat.inputText = "dig through the channel"
        workingChat.send()
        XCTAssertTrue(workingChat.isStreaming)
        XCTAssertTrue(assistant.isWorking(workingID))
        XCTAssertTrue(assistant.isAnyWorking)

        // Switch away mid-turn.
        assistant.select(firstID)
        XCTAssertFalse(assistant.activeChat === workingChat)
        XCTAssertTrue(assistant.isWorking(workingID), "the background tab's chip stays lit")

        try await waitForStreamEnd(workingChat)

        XCTAssertTrue(assistant.loadedChat(workingID) === workingChat, "the VM survived the switch")
        XCTAssertTrue(workingChat.messages.contains { $0.role == .assistant && $0.text == "background reply" })
        XCTAssertFalse(assistant.isWorking(workingID))
        XCTAssertFalse(assistant.isAnyWorking)
    }

    /// Closing a tab mid-turn cancels the stream FIRST: cancelling persists the
    /// partial reply, and that write has to land while the conversation still
    /// exists so the delete takes it along. Deleting first would leave the row
    /// orphaned (or fail), exactly what the explicit message delete guards
    /// against.
    func testClosingAStreamingTabLeavesNoOrphanedMessage() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target,
                                            aiService: MockClaudeService(events: [.text("half a repl")], thenHangs: true))
        _ = try XCTUnwrap(assistant.activeConversationID)
        let created = await assistant.newConversation()
        let secondID = try XCTUnwrap(created)
        let chat = try XCTUnwrap(assistant.activeChat)

        // A real mid-turn state: the reply has streamed part of its text.
        chat.inputText = "go"
        chat.send()
        // `fullText` is plain (observation-ignored) state: re-checked per main-actor turn, no clock.
        await untilTurn { chat.engine.liveTurn?.fullText == "half a repl" }
        XCTAssertTrue(chat.isStreaming)

        await assistant.close(secondID)

        XCTAssertFalse(chat.isStreaming)
        func leftovers() throws -> [ChatMessageRecord] {
            try manager.dbPool.read { db in try ChatMessageQueries.fetchByConversation(db, conversationID: secondID) }
        }
        XCTAssertTrue(try leftovers().isEmpty, "the cancelled turn's partial reply must not outlive the tab")
    }

    // MARK: - Auto-title

    func testNewTabIsAutoTitledFromItsFirstUserMessage() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let created = await assistant.newConversation()
        let newID = try XCTUnwrap(created)
        let chat = try XCTUnwrap(assistant.activeChat)

        chat.inputText = "Draft the rollout note for the release"
        chat.send()
        await assistant.writesSettled()

        let title = try XCTUnwrap(assistant.conversations.last?.title)
        XCTAssertEqual(title, "Draft the rollout note for the…")
        let stored = try await manager.dbPool.read { db in try ChatConversationQueries.fetchByID(db, id: newID) }
        XCTAssertEqual(stored?.title, title)
    }

    /// Only the FIRST message names the tab; later ones leave the title alone.
    func testAutoTitleOnlyAppliesToAStillUnnamedTab() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        _ = await assistant.newConversation()
        let chat = try XCTUnwrap(assistant.activeChat)

        chat.inputText = "first"
        chat.send()
        chat.inputText = "second"
        chat.send()
        await assistant.writesSettled()

        XCTAssertEqual(assistant.conversations.last?.title, "first")
    }

    /// Tab #1 carries the task title — a message there must not rename it.
    func testFirstTabKeepsItsTaskTitle() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let chat = try XCTUnwrap(assistant.activeChat)

        chat.inputText = "what should I do first?"
        chat.send()

        XCTAssertEqual(assistant.conversations.first?.title, "Task: ship feature")
    }

    func testAutoTitleCollapsesWhitespaceAndCaps() {
        XCTAssertEqual(TargetAssistantViewModel.autoTitle(from: "  hello\n  world  "), "hello world")
        XCTAssertEqual(
            TargetAssistantViewModel.autoTitle(from: String(repeating: "a", count: 40)),
            String(repeating: "a", count: 30) + "…"
        )
        XCTAssertTrue(TargetAssistantViewModel.isPlaceholderTitle(""))
        XCTAssertTrue(TargetAssistantViewModel.isPlaceholderTitle(TargetAssistantViewModel.newChatTitle))
        XCTAssertFalse(TargetAssistantViewModel.isPlaceholderTitle("Rollout plan"))
    }

    // MARK: - Target activity

    /// The host screen's next-step badge hangs off this callback, so it must be
    /// wired on every tab the container owns — not just the first.
    func testTargetActivityIsForwardedFromEveryTab() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        var notifications = 0
        assistant.onTargetActivity = { notifications += 1 }

        _ = await assistant.newConversation()
        let chat = try XCTUnwrap(assistant.activeChat)
        let action = ProposedAction(type: .updateStatus, reason: "done", status: "done")
        let card = TargetActionCard(messageID: UUID(), action: action, state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)

        XCTAssertEqual(notifications, 1)
    }

    // MARK: - Engines from the app-wide center

    private func makeCenteredContainer(
        _ manager: DatabaseManager, target: Target, ai: any AIServiceProtocol
    ) async -> (TargetAssistantViewModel, EmbeddedChatCenter) {
        let center = EmbeddedChatCenter(idleTTL: 0) { spec, gate in
            makeSurfaceEngine(spec, dbPool: manager.dbPool, ai: ai, gate: gate)
        }
        let assistant = TargetAssistantViewModel(target: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                                                 dbManager: manager, embeddedChats: center)
        _ = await assistant.readyChat()
        return (assistant, center)
    }

    func testATabsEngineComesFromTheCenterAndSurvivesItsSweep() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let (assistant, center) = await makeCenteredContainer(manager, target: target, ai: MockClaudeService())
        let chat = try XCTUnwrap(assistant.activeChat)
        XCTAssertTrue(center.loaded(chat.engine.spec.key) === chat.engine)
        center.sweep(now: Date().addingTimeInterval(3600))
        XCTAssertTrue(center.loaded(chat.engine.spec.key) === chat.engine, "the open tab holds its engine")
    }

    func testClosingATabReleasesItsEngine() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let (assistant, center) = await makeCenteredContainer(manager, target: target, ai: MockClaudeService())
        let created = await assistant.newConversation()
        let secondID = try XCTUnwrap(created)
        let key = try XCTUnwrap(assistant.activeChat).engine.spec.key
        await assistant.close(secondID)
        XCTAssertNil(center.loaded(key))
        XCTAssertEqual(center.count, 1, "the remaining tab keeps its engine")
    }

    /// A container as after a relaunch: the second tab was never opened, and its unsent text is a row.
    private func makeRelaunchedContainer(
        _ manager: DatabaseManager
    ) async throws -> (TargetAssistantViewModel, FakeChatTower, DatabaseDraftMirror, EmbeddedChatKey) {
        let target = try makeTarget(manager), contextID = String(target.id)
        let unopened = try await manager.dbPool.write { db -> Int64 in
            let id = try ChatConversationQueries.create(db, title: "b", contextType: "target", contextID: contextID).id
            _ = try ChatConversationQueries.create(db, title: "a", contextType: "target", contextID: contextID)
            try db.execute(sql: "UPDATE chat_conversations SET updated_at = 1 WHERE id = ?", arguments: [id])
            return id
        }
        let key = EmbeddedChatKey(contextType: "target", contextID: contextID, conversationID: unopened)
        try await manager.dbPool.write { try QueuedDraftQueries.save($0, key: key.description, text: "unsent", at: Date()) }
        let (writes, tower) = FakeChatTower.writes(manager.dbPool)
        let mirror = DatabaseDraftMirror()
        mirror.reader = manager.dbPool
        mirror.writes = writes
        let center = EmbeddedChatCenter(draftMirror: mirror) { spec, gate in
            makeSurfaceEngine(spec, dbPool: manager.dbPool, ai: MockClaudeService(), gate: gate)
        }
        let assistant = TargetAssistantViewModel(
            target: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower), dbManager: manager,
            writes: writes, embeddedChats: center)
        _ = await assistant.readyChat()
        XCTAssertEqual(assistant.conversations.count, 2)
        XCTAssertNil(assistant.loadedChat(unopened))
        return (assistant, tower, mirror, key)
    }

    func testClosingATabThatWasNeverOpenedClearsItsUnsentText() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let (assistant, _, mirror, key) = try await makeRelaunchedContainer(manager)
        await assistant.close(try XCTUnwrap(key.conversationID))
        await mirror.writesSettled()
        XCTAssertEqual(assistant.conversations.count, 1)
        let text = try await manager.dbPool.read { try QueuedDraftQueries.text($0, key: key.description) }
        XCTAssertNil(text)
    }

    func testARefusedCloseKeepsTheTabAndItsUnsentText() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let (assistant, tower, mirror, key) = try await makeRelaunchedContainer(manager)
        tower.refuse(.chatDelete, with: "busy")
        await assistant.close(try XCTUnwrap(key.conversationID))
        await mirror.writesSettled()
        XCTAssertEqual(assistant.conversations.count, 2)
        XCTAssertNotNil(assistant.errorMessage)
        let text = try await manager.dbPool.read { try QueuedDraftQueries.text($0, key: key.description) }
        XCTAssertEqual(text, "unsent")
    }

    func testDroppingADeletedTargetDropsItsEngines() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let embedded = EmbeddedChatCenter { spec, gate in
            makeSurfaceEngine(spec, dbPool: manager.dbPool, ai: MockClaudeService(), gate: gate)
        }
        let targets = TargetAssistantCenter()
        targets.embeddedChats = embedded
        targets.chatWrites = .fake(manager.dbPool)
        let container = targets.container(for: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                                          dbManager: manager)
        _ = await container.readyChat()
        XCTAssertEqual(embedded.count, 1)
        targets.drop(targetID: target.id)
        XCTAssertEqual(embedded.count, 0)
    }

    /// A decision waiting behind a failed turn keeps the container alive: its
    /// eviction would drop the decision before it reaches the assistant.
    func testFollowUpsWaitingBehindAFailedTurnCountAsWork() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        struct Boom: Error {}
        let assistant = await makeContainer(manager, target: target, aiService: MockClaudeService(error: Boom()))
        let chat = try XCTUnwrap(assistant.activeChat)
        chat.inputText = "go"
        chat.send()
        try await waitForStreamEnd(chat)
        let card = TargetActionCard(messageID: UUID(),
                                    action: ProposedAction(type: .addSubItem, reason: "r", text: "step"),
                                    state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        XCTAssertFalse(chat.isStreaming, "after a failure the follow-up waits for Retry or the next message")
        XCTAssertTrue(assistant.isAnyWorking)
    }

    /// A task deleted after a failed turn frees the follow-ups it held, so
    /// its container is no longer pinned.
    func testADeletedTaskReleasesTheFollowUpsItHeld() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        struct Boom: Error {}
        let assistant = await makeContainer(manager, target: target, aiService: MockClaudeService(error: Boom()))
        let chat = try XCTUnwrap(assistant.activeChat)
        chat.inputText = "go"
        chat.send()
        try await waitForStreamEnd(chat)
        let card = TargetActionCard(messageID: UUID(),
                                    action: ProposedAction(type: .addSubItem, reason: "r", text: "step"),
                                    state: .pending)
        chat.actionCards = [card]
        await chat.approve(card)
        XCTAssertTrue(assistant.isAnyWorking)

        try await manager.dbPool.write { db in try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [target.id]) }
        chat.inputText = "still there?"
        chat.send()  // refused: the task is gone
        chat.engine.retry()  // refused too
        XCTAssertTrue(chat.targetGone)
        XCTAssertFalse(chat.hasPendingWork)
        XCTAssertFalse(assistant.isAnyWorking)
    }

    // MARK: - Brainstorm (quiet start, part 3: which chat it uses)

    /// A container over a fake tower the test can refuse commands on.
    private func makeContainer(
        _ manager: DatabaseManager,
        target: Target,
        tower: FakeChatTower,
        aiService: @escaping @autoclosure () -> any AIServiceProtocol = MockClaudeService()
    ) async -> TargetAssistantViewModel {
        let targets = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let assistant = TargetAssistantViewModel(
            target: target, viewModel: targets, dbManager: manager, writes: ChatWrites(tower: tower)
        ) { conversationID in
            TargetChatViewModel(target: target, viewModel: targets, dbManager: manager,
                                conversationID: conversationID, aiService: aiService())
        }
        _ = await assistant.readyChat()
        return assistant
    }

    private func storedTitles(_ manager: DatabaseManager, target: Target) throws -> [String] {
        try conversationRows(manager, target: target).map(\.title)
    }

    private func messageTexts(_ manager: DatabaseManager, conversationID: Int64) throws -> [String] {
        try manager.dbPool.read { db in
            try ChatMessageQueries.fetchByConversation(db, conversationID: conversationID).map(\.text)
        }
    }

    /// D12: a chat with no messages is the brainstorm's. Its first title
    /// ("Task: …") and "New chat" both become the brainstorm's name; a name the
    /// owner gave stays.
    func testBrainstormUsesTheEmptyChat() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }

        // The target's first, never used tab.
        let first = try makeTarget(manager, text: "first target")
        var assistant = await makeContainer(manager, target: first)
        let firstChat = try XCTUnwrap(assistant.activeChat)
        var chat = await assistant.brainstormChat()
        XCTAssertTrue(chat === firstChat)
        XCTAssertEqual(try storedTitles(manager, target: first), ["Task: first target"], "named only once its mark is written")
        await assistant.nameBrainstorm(firstChat)?.value
        XCTAssertEqual(assistant.conversations.map(\.title), ["Brainstorm"])
        XCTAssertEqual(try storedTitles(manager, target: first), ["Brainstorm"])

        // An empty "New chat" beside a conversation.
        let second = try makeTarget(manager, text: "second target")
        assistant = await makeContainer(manager, target: second)
        let used = try XCTUnwrap(assistant.activeChat)
        used.inputText = "what should I do first?"
        used.send()
        try await waitForStreamEnd(used)
        _ = await assistant.newConversation()
        let empty = try XCTUnwrap(assistant.activeChat)
        chat = await assistant.brainstormChat()
        XCTAssertTrue(chat === empty)
        await assistant.nameBrainstorm(empty)?.value
        XCTAssertEqual(assistant.conversations.map(\.title), ["Task: second target", "Brainstorm"])
        XCTAssertEqual(try storedTitles(manager, target: second), ["Task: second target", "Brainstorm"])

        // An empty chat the owner named keeps its name.
        let third = try makeTarget(manager, text: "third target")
        assistant = await makeContainer(manager, target: third)
        let namedID = try XCTUnwrap(assistant.activeConversationID)
        await assistant.rename(namedID, to: "Numbers")
        let named = try XCTUnwrap(assistant.activeChat)
        chat = await assistant.brainstormChat()
        XCTAssertTrue(chat === named)
        XCTAssertNil(assistant.nameBrainstorm(named))
        XCTAssertEqual(try storedTitles(manager, target: third), ["Numbers"])
        XCTAssertNil(assistant.errorMessage)
    }

    /// The brainstorm's name survives its first message: the auto-title names
    /// only a tab that has none.
    func testBrainstormNameSurvivesItsFirstMessage() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let assistant = await makeContainer(manager, target: target)
        let brainstorm = await assistant.brainstormChat()
        let chat = try XCTUnwrap(brainstorm)

        let naming = assistant.nameBrainstorm(chat)
        chat.inputText = "Prepare the client demo"
        chat.send()
        try await waitForStreamEnd(chat)
        await naming?.value
        await assistant.writesSettled()

        XCTAssertEqual(try storedTitles(manager, target: target), ["Brainstorm"])
    }

    /// P34: beside a conversation the brainstorm gets a new tab. The old
    /// chat's rows, its name and the reply it is writing are untouched.
    func testBrainstormOpensANewTabBesideAConversation() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let running = MockClaudeService(events: [.sessionID("s1"), .text("Looking")], thenAwaitsRelease: true)
        let assistant = await makeContainer(manager, target: target, aiService: running)
        let oldID = try XCTUnwrap(assistant.activeConversationID)
        let oldChat = try XCTUnwrap(assistant.activeChat)
        oldChat.inputText = "Find the numbers"
        oldChat.send()
        await oldChat.engine.started()
        XCTAssertTrue(oldChat.isStreaming)
        // The reply's text is stored a moment after the stream starts.
        let isStored = await settles { (try? self.messageTexts(manager, conversationID: oldID)) == ["Find the numbers", "Looking"] }
        XCTAssertTrue(isStored)
        let rowsBefore = try messageTexts(manager, conversationID: oldID)

        let brainstorm = await assistant.brainstormChat()

        let chat = try XCTUnwrap(brainstorm)
        XCTAssertFalse(chat === oldChat)
        XCTAssertTrue(assistant.activeChat === chat, "the new tab is the one shown")
        XCTAssertEqual(assistant.conversations.map(\.title), ["Task: ship feature", "Brainstorm"])
        XCTAssertTrue(chat.messages.isEmpty, "the new chat does not see the old conversation")
        XCTAssertTrue(oldChat.isStreaming, "the old chat's reply goes on")
        XCTAssertTrue(assistant.loadedChat(oldID) === oldChat)
        XCTAssertEqual(try messageTexts(manager, conversationID: oldID), rowsBefore)

        running.release()
        try await waitForStreamEnd(oldChat)
        XCTAssertTrue(oldChat.messages.contains { $0.role == .assistant && $0.text == "Looking" })
        XCTAssertEqual(assistant.conversations.first?.title, "Task: ship feature")

        // A chat that has messages but no running reply is not entered either.
        assistant.select(oldID)
        let third = await assistant.brainstormChat()
        XCTAssertFalse(third === oldChat)
        XCTAssertFalse(third === chat)
        XCTAssertEqual(assistant.conversations.map(\.title), ["Task: ship feature", "Brainstorm", "Brainstorm 2"])
    }

    /// The new tab cannot be created: no chat, the reason, the other chats as
    /// they were, and the next press works.
    func testBrainstormTabFailureShowsTheReason() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let (_, tower) = FakeChatTower.writes(manager.dbPool)
        let assistant = await makeContainer(manager, target: target, tower: tower)
        let oldID = try XCTUnwrap(assistant.activeConversationID)
        let oldChat = try XCTUnwrap(assistant.activeChat)
        oldChat.inputText = "Find the numbers"
        oldChat.send()
        try await waitForStreamEnd(oldChat)
        let rowsBefore = try messageTexts(manager, conversationID: oldID)
        tower.refuse(.chatNew, with: "The daemon is not running.")

        let failed = await assistant.brainstormChat()

        XCTAssertNil(failed)
        let reason = try XCTUnwrap(assistant.errorMessage)
        XCTAssertTrue(reason.contains("The daemon is not running."), reason)
        XCTAssertEqual(assistant.conversations.map(\.id), [oldID])
        XCTAssertTrue(assistant.activeChat === oldChat)
        XCTAssertEqual(try messageTexts(manager, conversationID: oldID), rowsBefore)
        XCTAssertFalse(assistant.isCreating)

        tower.refuse(.chatNew, with: nil)
        let again = await assistant.brainstormChat()
        XCTAssertNotNil(again)
        XCTAssertEqual(assistant.conversations.map(\.title).last, "Brainstorm")
    }

    /// A tab list that could not be read is "unknown": no brainstorm tab is
    /// opened beside chats nobody can see.
    func testBrainstormOpensNoTabWhenTheChatsCannotBeRead() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        try await manager.dbPool.write { db in try db.execute(sql: "DROP TABLE chat_conversations") }
        let assistant = await makeContainer(manager, target: target)

        let chat = await assistant.brainstormChat()

        XCTAssertNil(chat)
        XCTAssertTrue(try XCTUnwrap(assistant.errorMessage).hasPrefix("Failed to load chats"))
    }

    /// A read that failed once is not final: the next press reads the chats
    /// again, and once they can be read the target gets its one chat.
    func testBrainstormReadsTheChatsAgainAfterAFailedRead() async throws {
        let (manager, path) = try makeManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        func rename(_ from: String, to name: String) async throws {
            try await manager.dbPool.writeWithoutTransaction { db in
                try db.execute(sql: "PRAGMA legacy_alter_table = ON; ALTER TABLE \(from) RENAME TO \(name);"
                    + " PRAGMA legacy_alter_table = OFF")
            }
        }
        try await rename("chat_conversations", to: "chat_conversations_away")
        let assistant = await makeContainer(manager, target: target)
        XCTAssertTrue(try XCTUnwrap(assistant.errorMessage).hasPrefix("Failed to load chats"))

        let unread = await assistant.brainstormChat()
        XCTAssertNil(unread, "still unreadable: no tab beside chats nobody can see")
        XCTAssertTrue(try XCTUnwrap(assistant.errorMessage).hasPrefix("Failed to load chats"))

        try await rename("chat_conversations_away", to: "chat_conversations")
        let chat = await assistant.brainstormChat()

        XCTAssertNotNil(chat)
        XCTAssertTrue(assistant.activeChat === chat)
        XCTAssertNil(assistant.errorMessage)
        XCTAssertEqual(try storedTitles(manager, target: target), ["Task: ship feature"], "one chat, no duplicate tab")
        XCTAssertEqual(assistant.conversations.map(\.title), ["Task: ship feature"])
    }

    /// C13: "Brainstorm", then "Brainstorm 2" and so on, past the highest
    /// number the target's tabs carry.
    func testBrainstormTabNames() {
        XCTAssertEqual(TargetAssistantViewModel.brainstormTitle(among: []), "Brainstorm")
        XCTAssertEqual(TargetAssistantViewModel.brainstormTitle(among: ["Task: ship", "New chat"]), "Brainstorm")
        XCTAssertEqual(TargetAssistantViewModel.brainstormTitle(among: ["Brainstorm"]), "Brainstorm 2")
        XCTAssertEqual(TargetAssistantViewModel.brainstormTitle(among: ["Brainstorm", "Brainstorm 2"]), "Brainstorm 3")
        XCTAssertEqual(TargetAssistantViewModel.brainstormTitle(among: [" Brainstorm 4 ", "Brainstorm"]), "Brainstorm 5",
                       "a closed tab's number is not given out again below the highest")
        XCTAssertEqual(TargetAssistantViewModel.brainstormTitle(among: ["Brainstorm 2"]), "Brainstorm 3")
        XCTAssertEqual(
            TargetAssistantViewModel.brainstormTitle(among: ["Brainstorm notes", "Brainstorm 0", "Brainstorm -3", "Brainstorm 2x"]),
            "Brainstorm", "only the app's own names count")
    }
}
