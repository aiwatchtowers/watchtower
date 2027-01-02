import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

/// A CLI double answering by subcommand (`args[1]`).
private final class DraftSaveRunner: CLIRunnerProtocol, @unchecked Sendable {
    typealias Handler = @Sendable ([String]) throws -> Data

    private let lock = NSLock()
    private var handlers: [String: Handler] = [:]

    func on(_ subcommand: String, _ handler: @escaping Handler) {
        lock.withLock { handlers[subcommand] = handler }
    }

    func run(args: [String]) async throws -> Data {
        let sub = args.count > 1 ? args[1] : ""
        let handler = lock.withLock { handlers[sub] }
        return try handler?(args) ?? Data()
    }

    func run(args: [String], stdin _: Data) async throws -> Data {
        try await run(args: args)
    }
}

/// Spec 2026-10-24 §4 (ask #528): a new draft's landed save takes its row
/// off the list, and its conversation becomes the saved automation's chat.
@MainActor
final class AutomationDraftSaveTests: XCTestCase {
    private var pool: DatabasePool!
    private var path = ""
    private var runner: DraftSaveRunner!

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        runner = DraftSaveRunner()
    }

    override func tearDown() async throws {
        pool = nil
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    private func makeViewModel() -> AutomationsViewModel {
        let model = AutomationsViewModel(dbPool: pool, cli: AutomationsCLI(runner: runner))
        model.chatWrites = .fake(pool)
        return model
    }

    /// An editor whose debounced checks never fire: the tests check by hand.
    private func makeEditor() throws -> AutomationEditorCenter {
        let sleep: (Duration) async -> Void = { _ in try? await Task.sleep(for: .seconds(3600)) }
        return AutomationEditorCenter(cli: AutomationsCLI(runner: runner), grants: { _ in [] },
                                      refresh: { _ in }, sleep: sleep)
    }

    /// One `automation_draft` conversation keyed `contextID`, with a cached
    /// draft (so it is a list row) and `messages` owner lines.
    private func insertDraft(_ contextID: String = "d1", messages: [String] = []) throws -> Int64 {
        let id = try pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
                VALUES ('New automation', 'automation_draft', ?, 0, 0)
                """, arguments: [contextID])
            let id = db.lastInsertedRowID
            for text in messages {
                try TestDatabase.insertChatMessage(db, conversationID: id, role: "user", text: text)
            }
            try AutomationDraftCacheQueries.append(db, conversationID: id,
                                                   entryJSON: #"{"recipe_text":"x","result":null,"error":"boom"}"#,
                                                   at: Date())
            return id
        }
        return id
    }

    private func cachedDrafts(_ conversationID: Int64) throws -> [String] {
        try pool.read { try AutomationDraftCacheQueries.entries($0, conversationID: conversationID) }
    }

    private func contextOf(_ conversationID: Int64) throws -> (String?, String?) {
        try pool.read { db in
            let row = try Row.fetchOne(db, sql: "SELECT context_type, context_id FROM chat_conversations WHERE id = ?",
                                       arguments: [conversationID])
            return (row?["context_type"], row?["context_id"])
        }
    }

    /// The bug: the save landed, yet the draft stayed listed (its cache
    /// file was never removed). The panel stays where it is: no `select(nil)`.
    func testSavedDraftRowLeavesTheList() async throws {
        let draft = try insertDraft()
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.draftRows.map(\.conversationID), [draft])
        let target = AutomationEditorTarget.newDraft(contextID: "d1", scope: .personal, startText: nil)
        vm.showEditor(target)

        await vm.draftSaved(contextID: "d1", conversationID: draft, automationID: 7)

        XCTAssertEqual(vm.draftRows, [])
        XCTAssertEqual(try cachedDrafts(draft), [], "the draft cache is removed")
        XCTAssertEqual(vm.panel, .editor(target), "the panel is the caller's to move, never emptied here")
        vm.refresh()
        XCTAssertEqual(vm.draftRows, [], "a re-read does not bring it back")
        XCTAssertNil(vm.lastError)
    }

    func testSavedDraftConversationBecomesAutomationChat() async throws {
        let draft = try insertDraft(messages: ["Every Friday, sum up the week", "Make it 4 pm"])
        let vm = makeViewModel()
        vm.refresh()

        await vm.draftSaved(contextID: "d1", conversationID: draft, automationID: 7)

        let found = try await DatabaseEmbeddedChatStore.conversationID(
            dbPool: pool, contextType: "automation", contextID: "7", title: "Automation: Digest")
        XCTAssertEqual(found, draft, "the automation's chat is the draft's conversation")
        let texts = try await pool.read { db in
            try ChatMessageQueries.fetchByConversation(db, conversationID: draft).map(\.text)
        }
        XCTAssertEqual(texts, ["Every Friday, sum up the week", "Make it 4 pm"])
        XCTAssertNil(vm.lastError)
    }

    /// The automation already has a chat with messages: it wins, nothing is
    /// merged or deleted, and the draft is only unlisted.
    func testRekeyKeepsExistingNonEmptyAutomationChat() async throws {
        let draft = try insertDraft(messages: ["draft line"])
        let existing = try await pool.write { db -> Int64 in
            let id = try ChatConversationQueries.create(db, title: "Automation: Digest", contextType: "automation",
                                                        contextID: "7").id
            try TestDatabase.insertChatMessage(db, conversationID: id, role: "user", text: "older line")
            return id
        }
        let moved = try await DatabaseEmbeddedChatStore.rekeyConversation(
            dbPool: pool, conversationID: draft, toContextType: "automation", contextID: "7")
        XCTAssertFalse(moved)

        let vm = makeViewModel()
        vm.refresh()
        await vm.draftSaved(contextID: "d1", conversationID: draft, automationID: 7)
        XCTAssertEqual(vm.draftRows, [])
        let draftContext = try contextOf(draft)
        XCTAssertEqual(draftContext.0, "automation_draft")
        XCTAssertEqual(draftContext.1, "d1")
        let found = try await DatabaseEmbeddedChatStore.conversationID(
            dbPool: pool, contextType: "automation", contextID: "7", title: "x")
        XCTAssertEqual(found, existing)
    }

    /// An empty automation chat gives way, in the same write.
    func testRekeyReplacesAnEmptyAutomationChat() async throws {
        let draft = try insertDraft(messages: ["draft line"])
        let empty = try await pool.write { db in
            try ChatConversationQueries.create(db, title: "Automation: Digest", contextType: "automation",
                                               contextID: "7").id
        }
        let moved = try await DatabaseEmbeddedChatStore.rekeyConversation(
            dbPool: pool, conversationID: draft, toContextType: "automation", contextID: "7")
        XCTAssertTrue(moved)
        let gone = try await pool.read { db in try ChatConversationQueries.fetchByID(db, id: empty) }
        XCTAssertNil(gone)
        XCTAssertEqual(try contextOf(draft).1, "7")

        let again = try await DatabaseEmbeddedChatStore.rekeyConversation(
            dbPool: pool, conversationID: draft, toContextType: "automation", contextID: "8")
        XCTAssertFalse(again, "only a draft conversation moves")
    }

    /// A save approved while the draft's reply still streams: the engine is
    /// let go of only once that turn ended and its writes landed.
    func testReleaseWaitsForStreamingTurn() async throws {
        let ai = ScriptedAIService()
        let pool = try XCTUnwrap(self.pool)
        let center = EmbeddedChatCenter { spec, gate in
            EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool,
                                                                            conversationID: spec.key.conversationID ?? 0),
                               aiService: ai, gate: gate)
        }
        let draft = try insertDraft()
        let key = EmbeddedChatKey(contextType: "automation_draft", contextID: "d1", conversationID: draft)
        let engine = center.engine(for: ChatSurfaceSpec(
            key: key, persistence: .database(conversationID: draft), toolAccess: .draftOnly, ownerInstructions: false,
            systemPrompt: { "S" }, emptyHint: ""))
        XCTAssertTrue(engine.send("Draft it"))
        await engine.started()
        XCTAssertTrue(engine.isStreaming)

        var released = false
        let release = Task {
            await center.releaseWhenIdle(key)
            released = true
        }
        for _ in 0..<20 { await Task.yield() }
        XCTAssertFalse(released, "a streaming turn holds the release")
        XCTAssertTrue(center.loaded(key) === engine)

        ai.emit(.text("Drafted."))
        ai.finish()
        await release.value
        XCTAssertTrue(released)
        XCTAssertNil(center.loaded(key))
        let reply = try await pool.read { db in
            try ChatMessageQueries.fetchByConversation(db, conversationID: draft).last
        }
        XCTAssertEqual(reply?.text, "Drafted.")
        XCTAssertEqual(reply?.status, "complete", "the turn ended by itself, never cut short")
    }

    /// An idle engine may hold messages that wait for a turn run elsewhere: letting go of it would lose them.
    func testReleaseWaitsForMessagesThatWait() async throws {
        let ai = ScriptedAIService()
        let pool = try XCTUnwrap(self.pool)
        let center = EmbeddedChatCenter { spec, gate in
            EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool,
                                                                            conversationID: spec.key.conversationID ?? 0),
                               aiService: ai, gate: gate)
        }
        let draft = try insertDraft()
        let key = EmbeddedChatKey(contextType: "automation_draft", contextID: "d1", conversationID: draft)
        let engine = center.engine(for: ChatSurfaceSpec(
            key: key, persistence: .database(conversationID: draft), toolAccess: .draftOnly, ownerInstructions: false,
            systemPrompt: { "S" }, emptyHint: ""))
        engine.setTurnHeldElsewhere(true)
        engine.draft = "Draft it"
        XCTAssertTrue(engine.sendDraft())
        XCTAssertFalse(engine.isBusy)

        var released = false
        let release = Task {
            await center.releaseWhenIdle(key)
            released = true
        }
        for _ in 0..<20 { await Task.yield() }
        XCTAssertFalse(released, "a waiting message holds the release")
        XCTAssertTrue(center.loaded(key) === engine)

        engine.setTurnHeldElsewhere(false)
        await engine.started()
        ai.emit(.text("Drafted."))
        ai.finish()
        await release.value
        XCTAssertNil(center.loaded(key))
        XCTAssertEqual(ai.calls.map { $0.persist?.ownerText }, ["Draft it"])
    }

    // MARK: - Words the draft's chat did not send

    /// A draft chat whose reply runs with "And on Mondays" waiting behind it, and the save that waits for it.
    private struct SavedMidReply {
        let ai: ScriptedAIService
        let mirror: WordsMirror
        let center: EmbeddedChatCenter
        let model: AutomationsViewModel
        let engine: EmbeddedChatEngine
        let conversationID: Int64
        let save: Task<Void, Never>
    }

    private static let waiting = "And on Mondays"

    private func chatSpec(_ type: String, _ contextID: String, _ conversationID: Int64) -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: type, contextID: contextID, conversationID: conversationID),
            persistence: .database(conversationID: conversationID), toolAccess: .draftOnly, ownerInstructions: false,
            systemPrompt: { "S" }, emptyHint: "")
    }

    private func saveMidReply() async throws -> SavedMidReply {
        let ai = ScriptedAIService()
        let mirror = WordsMirror()
        let pool = try XCTUnwrap(self.pool)
        let center = EmbeddedChatCenter(draftMirror: mirror) { spec, gate in
            EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool,
                                                                            conversationID: spec.key.conversationID ?? 0),
                               aiService: ai, gate: gate, draftMirror: mirror)
        }
        let draft = try insertDraft()
        let engine = center.engine(for: chatSpec("automation_draft", "d1", draft))
        XCTAssertTrue(engine.send("Draft it"))
        await engine.started()
        engine.draft = Self.waiting
        XCTAssertTrue(engine.sendDraft())
        XCTAssertEqual(engine.waiting.count, 1)
        let model = makeViewModel()
        model.embeddedChats = center
        model.refresh()
        let save = Task { await model.draftSaved(contextID: "d1", conversationID: draft, automationID: 7) }
        let left = await waitForCondition { model.draftRows.isEmpty }
        XCTAssertTrue(left, "the save waits for the reply")
        return SavedMidReply(ai: ai, mirror: mirror, center: center, model: model, engine: engine,
                             conversationID: draft, save: save)
    }

    /// The reply failed after Save: the message that waited is the automation chat's draft, once.
    func testWaitingWordsReachTheAutomationsChatWhenTheReplyFails() async throws {
        let saved = try await saveMidReply()
        saved.ai.finish(throwing: URLError(.networkConnectionLost))
        await saved.save.value

        let spec = chatSpec("automation", "7", saved.conversationID)
        XCTAssertEqual(saved.mirror.texts, [spec.key: Self.waiting], "a relaunch would not lose them either")
        XCTAssertEqual(saved.center.engine(for: spec).draft, Self.waiting)
        XCTAssertEqual(saved.mirror.texts, [:], "given back once")
        XCTAssertEqual(saved.ai.calls.count, 1, "nothing was sent")
        XCTAssertEqual(saved.model.movedChats, [:], "no open chat was replaced")
    }

    /// The owner stopped the reply, and typed on: a quote that waited leads its words, what was typed follows.
    func testWaitingWordsReachTheAutomationsChatWhenTheOwnerStops() async throws {
        let saved = try await saveMidReply()
        saved.engine.addQuote("every Friday")
        saved.engine.draft = "or daily"
        XCTAssertTrue(saved.engine.sendDraft())
        saved.engine.draft = "typed"
        saved.engine.stop()
        await saved.save.value

        let words = saved.center.engine(for: chatSpec("automation", "7", saved.conversationID)).draft
        XCTAssertTrue(words.contains("> every Friday"), words)
        XCTAssertTrue(words.hasSuffix("\(Self.waiting)\nor daily\ntyped"), words)
        XCTAssertEqual(saved.ai.calls.count, 1)
    }

    func testAWaitingMessageThatWasSentIsNotCarried() async throws {
        let saved = try await saveMidReply()
        saved.ai.emit(.text("Drafted."), .turnComplete("Drafted."), .done)
        saved.ai.finish()
        let went = await waitForCondition { saved.ai.calls.count == 2 }
        guard went else { return XCTFail("the waiting message did not go") }
        saved.ai.emit(.text("Done."), .turnComplete("Done."), .done)
        saved.ai.finish()
        await saved.save.value

        XCTAssertEqual(saved.mirror.texts, [:])
        XCTAssertEqual(saved.center.engine(for: chatSpec("automation", "7", saved.conversationID)).draft, "")
        XCTAssertEqual(saved.ai.calls.map { $0.persist?.ownerText }, ["Draft it", Self.waiting])
    }

    /// The automation's own chat has messages and is open: it stays, and the words go ahead of what is typed there.
    func testWaitingWordsGoAheadOfTheOpenAutomationChatsDraft() async throws {
        let existing = try await pool.write { db -> Int64 in
            let id = try ChatConversationQueries.create(db, title: "Automation: Digest", contextType: "automation",
                                                        contextID: "7").id
            try TestDatabase.insertChatMessage(db, conversationID: id, role: "user", text: "older line")
            return id
        }
        let saved = try await saveMidReply()
        let open = saved.center.engine(for: chatSpec("automation", "7", existing))
        open.draft = "typed"
        saved.ai.finish(throwing: URLError(.networkConnectionLost))
        await saved.save.value

        XCTAssertEqual(open.draft, "\(Self.waiting)\ntyped")
        XCTAssertTrue(saved.center.loaded(open.spec.key) === open)
        XCTAssertEqual(saved.mirror.texts, [:], "shown once")
        XCTAssertEqual(saved.model.movedChats, [:])
    }

    /// An open automation chat with no message yet is deleted by the move: its engine goes, its typed words follow the
    /// carried ones, and the editor is told to open the chat again.
    func testWaitingWordsReplaceAnOpenEmptyAutomationChat() async throws {
        let empty = try await pool.write { db in
            try ChatConversationQueries.create(db, title: "Automation: Digest", contextType: "automation",
                                               contextID: "7").id
        }
        let saved = try await saveMidReply()
        let open = saved.center.engine(for: chatSpec("automation", "7", empty))
        open.draft = "typed"
        saved.ai.finish(throwing: URLError(.networkConnectionLost))
        await saved.save.value

        XCTAssertNil(saved.center.loaded(open.spec.key))
        XCTAssertEqual(saved.model.movedChats, [7: 1])
        XCTAssertEqual(saved.center.engine(for: chatSpec("automation", "7", saved.conversationID)).draft,
                       "\(Self.waiting)\ntyped")
    }

    /// The old composer is emptied and the panel switched in one step: nothing can be typed into it in between.
    func testThePanelSwitchesAsTheWordsAreTaken() async throws {
        let pool = try XCTUnwrap(self.pool)
        let center = EmbeddedChatCenter(draftMirror: WordsMirror()) { spec, gate in
            EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool,
                                                                            conversationID: spec.key.conversationID ?? 0),
                               aiService: ScriptedAIService(), gate: gate)
        }
        let draft = try insertDraft()
        let engine = center.engine(for: chatSpec("automation_draft", "d1", draft))
        engine.draft = "typed"
        let model = makeViewModel()
        model.embeddedChats = center
        var switched = false
        let taken = expectation(description: "the words were taken")
        withObservationTracking { _ = engine.draft } onChange: {
            Task { @MainActor in
                XCTAssertTrue(switched, "the panel still shows the emptied composer")
                taken.fulfill()
            }
        }
        await model.draftSaved(contextID: "d1", conversationID: draft, automationID: 7) { switched = true }
        await fulfillment(of: [taken])
        XCTAssertEqual(engine.draft, "")
    }

    /// The move was refused: the words stay with their chat.
    func testWaitingWordsStayWithAChatThatCouldNotMove() async throws {
        let saved = try await saveMidReply()
        saved.model.chatWrites = .notReady
        saved.ai.finish(throwing: URLError(.networkConnectionLost))
        await saved.save.value

        XCTAssertNotNil(saved.model.lastError)
        XCTAssertEqual(saved.mirror.texts, [chatSpec("automation_draft", "d1", saved.conversationID).key: Self.waiting])
    }

    /// The chat path: the editor still holds the draft (`openNewDrafts`) and
    /// the automation already has a chat with messages, so nothing moves.
    /// The editor's draft is dropped too, so a re-read never lists it again.
    func testNonMovingRekeyDropsTheEditorDraftAndTheRow() async throws {
        let draft = try insertDraft(messages: ["draft line"])
        try await pool.write { db in
            let id = try ChatConversationQueries.create(db, title: "Automation: Digest", contextType: "automation",
                                                        contextID: "7").id
            try TestDatabase.insertChatMessage(db, conversationID: id, role: "user", text: "older line")
        }
        let editor = try makeEditor()
        let key = AutomationEditorCenter.newDraftKey(conversationID: draft)
        editor.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations",
                        startText: AutomationEditFixtures.recipe)
        let vm = makeViewModel()
        vm.openNewDrafts = { editor.openNewDraftNames }
        vm.discardEditorDraft = { editor.discard($0) }
        vm.refresh()
        XCTAssertEqual(vm.draftRows.map(\.conversationID), [draft])

        await vm.draftSaved(contextID: "d1", conversationID: draft, automationID: 7)

        XCTAssertNil(editor.drafts[key], "the saved draft's buffer is gone")
        XCTAssertEqual(try contextOf(draft).0, "automation_draft")
        vm.refresh()
        XCTAssertEqual(vm.draftRows, [], "a re-read does not bring it back")
    }

    /// Spec §4: the row leaves at once, even while the draft's reply still
    /// streams; only the re-key waits for that turn to end.
    func testRowLeavesAtOnceWhileATurnStreams() async throws {
        let ai = ScriptedAIService()
        let pool = try XCTUnwrap(self.pool)
        let center = EmbeddedChatCenter { spec, gate in
            EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool,
                                                                            conversationID: spec.key.conversationID ?? 0),
                               aiService: ai, gate: gate)
        }
        let draft = try insertDraft()
        let key = EmbeddedChatKey(contextType: "automation_draft", contextID: "d1", conversationID: draft)
        let engine = center.engine(for: ChatSurfaceSpec(
            key: key, persistence: .database(conversationID: draft), toolAccess: .draftOnly, ownerInstructions: false,
            systemPrompt: { "S" }, emptyHint: ""))
        XCTAssertTrue(engine.send("Draft it"))
        await engine.started()
        let vm = makeViewModel()
        vm.embeddedChats = center
        vm.refresh()
        XCTAssertEqual(vm.draftRows.map(\.conversationID), [draft])

        let saved = Task { await vm.draftSaved(contextID: "d1", conversationID: draft, automationID: 7) }
        let left = await waitForCondition { vm.draftRows.isEmpty }
        XCTAssertTrue(left)
        XCTAssertTrue(engine.isStreaming, "the row left before the turn ended")
        XCTAssertEqual(try cachedDrafts(draft), [])
        XCTAssertEqual(try contextOf(draft).0, "automation_draft", "the re-key waits for the turn")
        // The streaming turn drafts again: a re-read meanwhile still lists nothing.
        try await pool.write { db in
            try AutomationDraftCacheQueries.append(db, conversationID: draft,
                                                   entryJSON: #"{"recipe_text":"y","result":null,"error":"boom"}"#,
                                                   at: Date())
        }
        vm.refresh()
        XCTAssertEqual(vm.draftRows, [])

        ai.emit(.text("Drafted."))
        ai.finish()
        await saved.value
        XCTAssertEqual(try contextOf(draft).0, "automation")
        XCTAssertEqual(try contextOf(draft).1, "7")
        XCTAssertEqual(try cachedDrafts(draft), [], "the turn's late draft is removed too")
        XCTAssertNil(center.loaded(key))
        vm.refresh()
        XCTAssertEqual(vm.draftRows, [])
    }

    /// A refused save leaves nothing to unlist: the editor names no saved
    /// automation, so `draftSaved` is never called and the row stays.
    func testFailedSaveKeepsDraft() async throws {
        let draft = try insertDraft()
        runner.on("validate") { _ in try AutomationEditFixtures.validateJSON(approval: "hn") }
        runner.on("save") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "could not write the recipe")
        }
        let editor = try makeEditor()
        let key = AutomationEditorCenter.newDraftKey(conversationID: draft)
        editor.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations",
                        startText: AutomationEditFixtures.recipe)
        await editor.check(key)
        guard case let .review(plan) = editor.saving[key] else {
            return XCTFail("expected a checked plan, got \(String(describing: editor.saving[key]))")
        }
        await editor.commit(key, plan: plan, turnOn: true)
        guard case .failed = editor.saving[key] else {
            return XCTFail("expected a failed save, got \(String(describing: editor.saving[key]))")
        }
        XCTAssertNil(editor.savedIDs[key])
        XCTAssertNil(editor.settleUnwatched(key), "a failed save names no automation to unlist")

        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.draftRows.map(\.conversationID), [draft])
        XCTAssertEqual(try contextOf(draft).0, "automation_draft", "the conversation stays a draft's")
        editor.discard(key)
    }

    /// A new draft's save that landed with its panel away: settling names
    /// the automation it wrote, so the caller unlists the draft.
    func testSettleUnwatchedNamesALandedNewDraftSave() async throws {
        let draft = try insertDraft()
        runner.on("validate") { _ in try AutomationEditFixtures.validateJSON(approval: "hn") }
        runner.on("save") { _ in
            Data(#"{"automation_id":7,"path":"/acme/automations/digest.md","approval_hash":"hn","confirmed":true}"#.utf8)
        }
        let editor = try makeEditor()
        let key = AutomationEditorCenter.newDraftKey(conversationID: draft)
        editor.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations",
                        startText: AutomationEditFixtures.recipe)
        await editor.check(key)
        guard case let .review(plan) = editor.saving[key] else {
            return XCTFail("expected a checked plan, got \(String(describing: editor.saving[key]))")
        }
        await editor.commit(key, plan: plan, turnOn: false)
        XCTAssertEqual(editor.saving[key], .done)
        XCTAssertEqual(editor.settleUnwatched(key), 7)
        XCTAssertNil(editor.saving[key])
    }
}

@MainActor
private final class WordsMirror: EmbeddedDraftMirror {
    private(set) var texts: [EmbeddedChatKey: String] = [:]
    func save(_ text: String, for key: EmbeddedChatKey) { texts[key] = text }
    func clear(for key: EmbeddedChatKey) { texts[key] = nil }
    func restore(for key: EmbeddedChatKey) -> String? { texts[key] }
}
