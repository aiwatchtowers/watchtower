import GRDB
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The Discuss chat on a session decision (board #2640, Task 7): its key
/// mirrors Go's, its surface is draft-only on the strong tier, its prompt
/// carries the decision and what settled it, and its center opens one
/// conversation with one hidden first turn.
@MainActor
final class SessionDecisionDiscussSurfaceTests: XCTestCase {
    private var pool: DatabasePool!
    private var path = ""
    private let ai = ScriptedAIService()
    private var writes: ChatWrites!
    private var tower: FakeChatTower!
    private var chats: EmbeddedChatCenter!
    private var center: SessionDecisionDiscussCenter!
    private var catalog: AIModelCatalog!
    private var workbench: Int64 = 0

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        (writes, tower) = FakeChatTower.writes(pool)
        workbench = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme", folder: "/tmp/acme-home") }
        let (pool, writes, ai) = try (XCTUnwrap(pool), XCTUnwrap(writes), ai)
        chats = EmbeddedChatCenter(gate: EmbeddedStreamGate(limit: 3)) { spec, gate in
            EmbeddedChatEngine(spec: spec,
                               store: DatabaseEmbeddedChatStore(dbPool: pool, writes: writes,
                                                                conversationID: spec.key.conversationID ?? 0),
                               aiService: ai, gate: gate)
        }
        catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "DecisionDiscuss-\(UUID().uuidString)"))
        center = SessionDecisionDiscussCenter(dbPool: pool, defaults: defaults)
        center.chats = chats
        center.chatWrites = writes
        center.catalog = catalog
        center.configProvider = { "claude" }
    }

    override func tearDown() async throws {
        // No engine may still write when the database goes.
        await chats?.finishAllAsPartialForQuit()
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Fixtures

    private func insertSession(folderID: Int64?) throws -> Int64 {
        let workbench = workbench
        return try pool.write { db in
            try db.execute(sql: """
                INSERT INTO terminal_sessions (project_id, kind, title, folder_path, workbench_folder_id)
                VALUES (?, 'shell', 'Session 7', '/tmp/acme-home', ?)
                """, arguments: [workbench, folderID])
            return db.lastInsertedRowID
        }
    }

    private func insertFolder(_ path: String, position: Int) throws -> Int64 {
        let workbench = workbench
        return try pool.write { db in
            try db.execute(sql: """
                INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
                VALUES (?, ?, ?, 'owner', ?)
                """, arguments: [workbench, path, position, (path as NSString).lastPathComponent])
            return db.lastInsertedRowID
        }
    }

    private func insertDecision(
        sessionID: Int64? = nil,
        targetID: Int64? = nil,
        askID: Int64? = nil,
        by: String = "agent",
        decision: String = "Lock file is created 0600",
        why: String = "the app is single-user",
        ifWrong: String = "a second user cannot start it",
        quote: String = ""
    ) throws -> SessionDecision {
        let workbench = workbench
        let id = try pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO session_decisions (workbench_id, session_id, target_id, ask_id, decided_by, decision, why,
                                               if_wrong, owner_quote)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
                """, arguments: [workbench, sessionID, targetID, askID, by, decision, why, ifWrong, quote])
            return db.lastInsertedRowID
        }
        return try XCTUnwrap(try pool.read { try SessionDecisionQueries.decision($0, id: id) })
    }

    private func hiddenTurns() -> [ScriptedAIService.Call] {
        ai.calls.filter { $0.persist?.ownerText == nil && $0.prompt.hasSuffix(SessionDecisionDiscussPrompt.firstTurn) }
    }

    private func conversationCount() throws -> Int {
        try pool.read {
            try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM chat_conversations WHERE context_type = ?",
                             arguments: [SessionDecisionDiscussKey.contextType]) ?? 0
        }
    }

    // MARK: - Key, spec, purpose

    func testContextIDMatchesGo() {
        XCTAssertEqual(SessionDecisionDiscussKey.contextType, "session_decision_discuss")
        XCTAssertEqual(SessionDecisionDiscussKey.contextID(workbenchID: 7, decisionID: 42), "7:42")
    }

    func testSpecIsDraftOnlyStrongTier() throws {
        let decision = try insertDecision()
        let spec = SessionDecisionDiscussSurface.spec(
            decision: decision, ask: nil, target: nil, conversationID: 9, folder: "/tmp/acme-home",
            configProvider: { "claude" }, catalog: catalog)
        XCTAssertEqual(spec.key.contextType, SessionDecisionDiscussKey.contextType)
        XCTAssertEqual(spec.key.contextID, "\(workbench):\(decision.id)")
        XCTAssertEqual(spec.key.conversationID, 9)
        XCTAssertEqual(spec.persistence, .database(conversationID: 9))
        XCTAssertEqual(spec.toolAccess, .draftOnly, "the assistant never changes anything")
        let options = spec.runOptions()
        XCTAssertNil(options.model, "the strong tier")
        XCTAssertNil(options.provider, "the config's provider")
        XCTAssertEqual(options.readFolder, "/tmp/acme-home")
        XCTAssertEqual(spec.systemPrompt(), SessionDecisionDiscussPrompt.system(decision: decision, ask: nil, target: nil))
        XCTAssertEqual(spec.emptyHint, SessionDecisionDiscussCopy.emptyHint)

        let ollama = SessionDecisionDiscussSurface.spec(
            decision: decision, ask: nil, target: nil, conversationID: 9, folder: "/tmp/acme-home",
            configProvider: { "ollama" }, catalog: catalog)
        XCTAssertNil(ollama.runOptions().readFolder, "ai query refuses --read-folder for a provider without file tools")
    }

    func testFolderToolsProviderReadsTheFolderWithoutToolMode() throws {
        let decision = try insertDecision()
        let spec = SessionDecisionDiscussSurface.spec(
            decision: decision, ask: nil, target: nil, conversationID: 9, folder: "/tmp/acme-home",
            configProvider: { "opencode" }, catalog: catalog)
        let options = spec.runOptions()
        XCTAssertEqual(options.readFolder, "/tmp/acme-home")
        XCTAssertNil(spec.turnToolMode(turnID: "t", options: options, provider: "opencode"))
    }

    func testPurposeIsDecisionDiscuss() throws {
        let decision = try insertDecision()
        let spec = SessionDecisionDiscussSurface.spec(
            decision: decision, ask: nil, target: nil, conversationID: 9, folder: "", configProvider: { "claude" },
            catalog: catalog)
        XCTAssertEqual(spec.runOptions().purpose, "decision.discuss")
        XCTAssertEqual(SessionDecisionDiscussKey.purpose, "decision.discuss")
        let shown = LLMPurposeNames.display(purpose: SessionDecisionDiscussKey.purpose)
        XCTAssertEqual(shown.name, "Decision discussions")
        XCTAssertEqual(shown.group, "Workbench")
    }

    // MARK: - Prompt

    func testSystemPromptCarriesDecisionWhyIfWrongDecidedByAskAndTarget() throws {
        let workbench = workbench
        let payload = #"{"questions":[{"id":"q1","question":"Where does the Learn card link?","#
            + #""options":[{"label":"Projects tab"},{"label":"Docs"}]}]}"#
        let answer = try OwnerAskAnswer(answers: [.init(id: "q1", labels: ["Projects tab"], other: "keep it simple")],
                                        note: "fine by me").encoded()
        let askID = try pool.write {
            try TestDatabase.insertOwnerAsk($0, projectID: workbench, title: "Learn card link", payload: payload,
                                            status: "answered", answer: answer)
        }
        let ask = try XCTUnwrap(try pool.read { try OwnerAskQueries.ask($0, id: askID, projectID: workbench) })
        let decision = try insertDecision(
            askID: askID, by: "owner", decision: "The Learn card links to the projects tab",
            why: "every workbench is listed there", ifWrong: "a new user sees an empty page", quote: "go with the projects tab")
        let prompt = SessionDecisionDiscussPrompt.system(
            decision: decision, ask: ask, target: (title: "Learn card", intent: "Point new users somewhere useful"))
        for part in ["The Learn card links to the projects tab", "every workbench is listed there",
                     "a new user sees an empty page", "Who decided: the owner", "go with the projects tab",
                     "Learn card link", "Where does the Learn card link?", "Answer: Projects tab; keep it simple",
                     "fine by me", "Target: Learn card", "Intent: Point new users somewhere useful"] {
            XCTAssertTrue(prompt.contains(part), "the prompt lacks \(part)")
        }

        let bare = try insertDecision(by: "agent", decision: "Retry the upload once", why: "", ifWrong: "")
        let plain = SessionDecisionDiscussPrompt.system(decision: bare, ask: nil, target: nil)
        XCTAssertTrue(plain.contains("Retry the upload once"))
        XCTAssertTrue(plain.contains("Who decided: the agent on its own"))
        for absent in ["The ask that settled it", "Target:", "Intent:", "Why:", "If it is wrong:", "owner's words"] {
            XCTAssertFalse(plain.contains(absent), "a decision without it gets no \(absent)")
        }
        let watchman = try insertDecision(by: "watchman")
        XCTAssertTrue(SessionDecisionDiscussPrompt.system(decision: watchman, ask: nil, target: nil).contains("Watchman"))
    }

    /// Watchman settled it: the ask's answers and note are Watchman's,
    /// never "the owner's".
    func testWatchmanAnswersAreNotTheOwners() throws {
        let workbench = workbench
        let payload = #"{"questions":[{"id":"q1","question":"Retry?","options":[{"label":"Once"},{"label":"Never"}]}]}"#
        let answer = try OwnerAskAnswer(answers: [.init(id: "q1", labels: ["Once"])], note: "usual rule").encoded()
        let askID = try pool.write {
            try TestDatabase.insertOwnerAsk($0, projectID: workbench, title: "Flaky upload", payload: payload,
                                            status: "answered", answer: answer)
        }
        let ask = try XCTUnwrap(try pool.read { try OwnerAskQueries.ask($0, id: askID, projectID: workbench) })
        let twin = SessionDecisionDiscussPrompt.system(decision: try insertDecision(askID: askID, by: "watchman"),
                                                       ask: ask, target: nil)
        XCTAssertTrue(twin.contains("Questions and Watchman's answers:"))
        XCTAssertTrue(twin.contains("Watchman's note: usual rule"))
        XCTAssertFalse(twin.contains("the owner's answers"), twin)
        XCTAssertFalse(twin.contains("The owner's note"), twin)
        let owner = SessionDecisionDiscussPrompt.system(decision: try insertDecision(askID: askID, by: "owner"),
                                                        ask: ask, target: nil)
        XCTAssertTrue(owner.contains("Questions and the owner's answers:"))
        XCTAssertTrue(owner.contains("The owner's note: usual rule"))
    }

    /// A review's "changes" verdict carries its request in margin comments.
    func testReviewCommentsReachThePrompt() throws {
        let workbench = workbench
        let anchor = CommentAnchor(quote: "retry forever", prefix: "", suffix: "", heading: "Uploads")
        let headed = CommentAnchor(quote: "", prefix: "", suffix: "", heading: "Errors")
        let answer = try OwnerAskAnswer(verdict: .changes, comments: [
            .init(anchor: anchor, body: "Cap it at one retry"), .init(anchor: headed, body: "Report the failure")
        ]).encoded()
        let askID = try pool.write {
            try TestDatabase.insertOwnerAsk($0, projectID: workbench, kind: "review", title: "Upload spec",
                                            docPath: "docs/spec.md", status: "answered", answer: answer)
        }
        let ask = try XCTUnwrap(try pool.read { try OwnerAskQueries.ask($0, id: askID, projectID: workbench) })
        let prompt = SessionDecisionDiscussPrompt.system(decision: try insertDecision(askID: askID, by: "owner"),
                                                         ask: ask, target: nil)
        XCTAssertTrue(prompt.contains("Review verdict: changes"))
        XCTAssertTrue(prompt.contains("The owner's review comments:"))
        XCTAssertTrue(prompt.contains(#"- On "retry forever": Cap it at one retry"#))
        XCTAssertTrue(prompt.contains("- On Errors: Report the failure"))
    }

    /// The agent's text is data: a fence inside it never closes the block.
    func testPromptFencesTheAgentsText() throws {
        let decision = try insertDecision(decision: "Use ```` fences ```` here")
        let prompt = SessionDecisionDiscussPrompt.system(decision: decision, ask: nil, target: nil)
        XCTAssertTrue(prompt.contains("`````\nDecision: Use"))
    }

    // MARK: - Folder

    func testReadFolderIsSessionFolderElseFirstWorkbenchFolder() throws {
        let second = try insertFolder("/tmp/acme-second", position: 1)
        let session = try insertSession(folderID: second)
        let fromSession = try insertDecision(sessionID: session)
        let noSession = try insertDecision()
        func folder(_ decision: SessionDecision, hidden: Set<Int64> = []) throws -> String? {
            try pool.read {
                try SessionDecisionDiscussSurface.readFolder($0, decision: decision, hiddenSessions: hidden)
            }
        }
        XCTAssertEqual(try folder(fromSession), "/tmp/acme-second", "the session's folder")
        XCTAssertEqual(try folder(noSession), "/tmp/acme-home", "no session: the workbench's first folder")
        XCTAssertEqual(try folder(fromSession, hidden: [session]), "/tmp/acme-home",
                       "a session in its delete's Undo window counts as gone")

        try pool.write {
            try $0.execute(sql: "UPDATE workbench_folders SET removed_at = '2026-12-04' WHERE id = ?", arguments: [second])
        }
        XCTAssertEqual(try folder(fromSession), "/tmp/acme-home", "a removed folder falls back")
        try pool.write { try $0.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-12-04'") }
        XCTAssertEqual(try folder(fromSession), "/tmp/acme-home", "a session being deleted counts as gone")
        try pool.write { try $0.execute(sql: "UPDATE workbench_folders SET removed_at = '2026-12-04'") }
        XCTAssertNil(try folder(noSession), "no live folder of its own: none, never a path another bench owns")
    }

    /// A workbench with no live folder: the turn runs without one, on the
    /// decision alone.
    func testWorkbenchWithoutALiveFolderReadsNoFolder() async throws {
        try await pool.write { try $0.execute(sql: "UPDATE workbench_folders SET removed_at = '2026-12-04'") }
        let decision = try insertDecision()
        await center.open(decision.id)
        await center.engine(for: decision.id)?.started()
        XCTAssertEqual(ai.calls.count, 1)
        XCTAssertNil(ai.calls.first?.readFolder)
    }

    // MARK: - Center

    func testOpenStartsOneHiddenFirstTurnAndReopenKeepsTheChat() async throws {
        let decision = try insertDecision()
        await center.open(decision.id)
        let engine = try XCTUnwrap(center.engine(for: decision.id))
        await engine.started()
        XCTAssertEqual(hiddenTurns().count, 1)
        XCTAssertEqual(engine.spec.key.contextID, "\(workbench):\(decision.id)")
        XCTAssertEqual(ai.calls.first?.readFolder, "/tmp/acme-home")
        let conversationID = try XCTUnwrap(engine.spec.key.conversationID)
        let stored = try await pool.read { try ChatConversationQueries.fetchByID($0, id: conversationID) }
        XCTAssertEqual(stored?.title, "Decision #\(decision.id)")

        ai.emit(.text("The lock file is private to you."), .done)
        ai.finish()
        _ = await waitForCondition { !engine.isBusy }
        await engine.finished()

        await center.open(decision.id)
        XCTAssertTrue(center.engine(for: decision.id) === engine, "reopening shows the same chat")
        XCTAssertEqual(hiddenTurns().count, 1, "no second explanation")
        XCTAssertEqual(try conversationCount(), 1)
    }

    /// Back while the conversation is found: the open makes no engine and
    /// starts no turn.
    func testCancelledOpenStartsNothing() async throws {
        let decision = try insertDecision()
        let center = try XCTUnwrap(center)
        let open = Task { @MainActor in
            withUnsafeCurrentTask { $0?.cancel() }
            await center.open(decision.id)
        }
        await open.value
        XCTAssertNil(center.engine(for: decision.id))
        XCTAssertTrue(ai.calls.isEmpty)
        XCTAssertNil(center.errors[decision.id])
    }

    /// Retry, then Back before chat.new answered: the open is the pane's
    /// and goes with it — no engine, no turn.
    func testRetryThenBackMakesNoEngine() async throws {
        let decision = try insertDecision()
        let (stream, release) = AsyncStream<Void>.makeStream()
        let (reached, reach) = AsyncStream<Void>.makeStream()
        tower.beforeApply = { command in
            guard command == .chatNew else { return }
            reach.yield()
            for await _ in stream {}
        }
        let opener = SessionDecisionDiscussOpener()
        opener.open(decision.id, in: center)
        let task = try XCTUnwrap(opener.task)
        // An open that ends without reaching chat.new ends the wait too.
        let watcher = Task { await task.value; reach.finish() }
        var waiting = reached.makeAsyncIterator()
        guard await waiting.next() != nil else {
            XCTFail("the open ended before chat.new: \(center.errors[decision.id] ?? "no error")")
            return
        }
        opener.cancel()  // Back: the pane's onDisappear
        center.close(decision.id)
        release.finish()
        await task.value
        await watcher.value
        XCTAssertNil(center.engine(for: decision.id))
        XCTAssertEqual(chats.count, 0)
        XCTAssertTrue(ai.calls.isEmpty)
        XCTAssertNil(center.errors[decision.id])
    }

    /// Back forgets the chat's key and error; the engine stays in the chat
    /// center by key, and the next open finds it.
    func testCloseForgetsTheChatButNotItsEngine() async throws {
        let decision = try insertDecision()
        await center.open(decision.id)
        let engine = try XCTUnwrap(center.engine(for: decision.id))
        center.close(decision.id)
        XCTAssertNil(center.engine(for: decision.id))
        XCTAssertTrue(chats.loaded(engine.spec.key) === engine)
        await center.open(decision.id)
        XCTAssertTrue(center.engine(for: decision.id) === engine)
    }

    /// Two panes on one decision (the Decisions page over a session report
    /// still mounted under it): Back in one leaves the other its chat.
    func testBackInOnePaneKeepsTheOthersChat() async throws {
        let decision = try insertDecision()
        center.retain(decision.id)  // the report's pane
        await center.open(decision.id)
        center.retain(decision.id)  // the page's pane
        await center.open(decision.id)
        let engine = try XCTUnwrap(center.engine(for: decision.id))
        await engine.started()

        center.close(decision.id)  // Back on the page
        XCTAssertTrue(center.engine(for: decision.id) === engine, "the report's pane keeps the live chat")
        ai.emit(.text("Private to you."), .done)
        ai.finish()
        _ = await waitForCondition { !engine.isBusy }
        await engine.finished()
        XCTAssertEqual(engine.messages.last?.message.text, "Private to you.")
        XCTAssertEqual(ai.calls.count, 1)

        center.close(decision.id)  // the report's pane goes too
        XCTAssertNil(center.engine(for: decision.id))
    }

    /// Back while the explanation streams, then back to the chat: the same
    /// engine carries the reply on, and no second turn starts.
    func testLeavingMidStreamKeepsTheReply() async throws {
        let decision = try insertDecision()
        await center.open(decision.id)
        let engine = try XCTUnwrap(center.engine(for: decision.id))
        await engine.started()
        ai.emit(.text("The lock file is "))
        _ = await waitForCondition { engine.liveTurn?.text.isEmpty == false }

        center.close(decision.id)
        XCTAssertTrue(engine.isBusy, "leaving never stops the turn")
        await center.open(decision.id)
        XCTAssertTrue(center.engine(for: decision.id) === engine)
        XCTAssertTrue(engine.isBusy)

        ai.emit(.text("private to you."), .done)
        ai.finish()
        _ = await waitForCondition { !engine.isBusy }
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1, "no second turn")
        let conversationID = try XCTUnwrap(engine.spec.key.conversationID)
        let rows = try await pool.read { try ChatMessageQueries.fetchByConversation($0, conversationID: conversationID) }
        XCTAssertEqual(rows.last?.status, "complete")
        XCTAssertEqual(rows.last?.text, "The lock file is private to you.")
    }

    func testOpenOfAGoneDecisionIsFinal() async throws {
        await center.open(999)
        XCTAssertEqual(center.errors[999], "This decision no longer exists.")
        XCTAssertFalse(center.offersRetry(999))
        XCTAssertNil(center.engine(for: 999))
        XCTAssertEqual(try conversationCount(), 0)
    }

    /// Discuss opens the chat in the list's own place, and only where a
    /// chat center can run the assistant.
    func testDiscussOpensInTheListsPlaceOnlyWithAChatCenter() throws {
        let decision = try insertDecision()
        let decisions = SessionDecisionsViewModel(dbPool: pool, scope: .workbench(workbench))
        SessionDecisionActions().discussing(in: decisions, center: center).onDiscuss?(decision)
        XCTAssertEqual(decisions.discussing, decision)
        XCTAssertNil(SessionDecisionActions().discussing(in: decisions, center: nil).onDiscuss)
        center.chats = nil
        XCTAssertNil(SessionDecisionActions().discussing(in: decisions, center: center).onDiscuss, "no CLI: disabled")
    }

    func testWithoutChatsNothingOpens() async throws {
        let decision = try insertDecision()
        center.chats = nil
        XCTAssertFalse(center.isAvailable)
        await center.open(decision.id)
        XCTAssertNil(center.engine(for: decision.id))
        XCTAssertEqual(try conversationCount(), 0)
    }
}
