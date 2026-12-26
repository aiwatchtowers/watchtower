import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// "Change it in words" and the "New automation" chat (spec §11, §12.2).
/// AGENT-04 as amended (spec §14.5): `automation_editor` is an action
/// surface; under ollama it is draft-only.
@MainActor
final class AutomationEditorChatSurfaceTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() async throws {
        try await super.setUp()
        // AGENT-04 reads the registry's kind from the shared catalog.
        await MainActor.run { ProviderCatalogFixture.seedShared() }
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private var pool: DatabasePool { dbManager.dbPool }

    private func makeAutomation(recipe: String = "---\nname: \"Digest\"\n---\nfirst text\n") throws -> Automation {
        try pool.write { db in
            let id = try TestDatabase.insertAutomation(db, slug: "digest", name: "Digest")
            try db.execute(sql: "UPDATE automations SET recipe_text = ? WHERE id = ?", arguments: [recipe, id])
            return try XCTUnwrap(try AutomationQueries.fetchAutomation(db, id: id))
        }
    }

    private func spec(_ automation: Automation, provider: String = "claude") async throws -> ChatSurfaceSpec {
        let conversationID = try await AutomationEditorChatSurface.conversationID(for: automation, dbPool: pool)
        return AutomationEditorChatSurface.spec(automation: automation, provider: provider,
                                                conversationID: conversationID, dbPool: pool, skillsDir: nil)
    }

    private func newSpec(
        draftID: String = "draft-1",
        workbench: AutomationEditorChatSurface.NewWorkbench? = nil,
        provider: String = "claude"
    ) async throws -> ChatSurfaceSpec {
        let contextID = AutomationEditorChatSurface.draftContextID(draftID: draftID, workbenchID: workbench?.id)
        let conversationID = try await AutomationEditorChatSurface.newConversationID(contextID: contextID, dbPool: pool)
        return AutomationEditorChatSurface.newSpec(provider: provider, contextID: contextID, workbench: workbench,
                                                   conversationID: conversationID, dbPool: pool, skillsDir: nil)
    }

    private func center(_ ai: any AIServiceProtocol) -> EmbeddedChatCenter {
        let pool = self.pool
        return EmbeddedChatCenter { spec, gate in makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate) }
    }

    private func controller(
        _ center: EmbeddedChatCenter,
        spec: ChatSurfaceSpec,
        onSaved: @escaping (Int64?) -> Void = { _ in }
    ) -> AutomationEditorChat {
        AutomationEditorChat(conversationID: spec.key.conversationID ?? 0, dbPool: pool, toolsAvailable: true,
                             center: center, cliRunner: FakeCLIRunner(), onSaved: onSaved) { _ in spec }
    }

    // MARK: - AGENT-04 (amended)

    func testSpecIsActionsAutomationEditor() async throws {
        let spec = try await spec(try makeAutomation())
        XCTAssertEqual(spec.toolAccess, .actions(surface: "automation_editor"))
        XCTAssertEqual(spec.key.contextType, "automation")
        XCTAssertEqual(spec.persistence, .database(conversationID: try XCTUnwrap(spec.key.conversationID)))
        let prompt = spec.systemPrompt()
        XCTAssertTrue(prompt.contains(AgentToolsContract.promptBlock(surface: .automationEditor)))
        XCTAssertTrue(prompt.contains("Load the `create-automation` skill with `load_skill` before drafting."))
        XCTAssertTrue(prompt.contains("Always pass `slug: \"digest\"` to `draft_automation`"))
        XCTAssertTrue(prompt.contains("Scope: personal"))
    }

    func testToolModeCarriesAutomationEditorSurfaceAndContext() async throws {
        let automation = try makeAutomation()
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let spec = try await spec(automation)
        let engine = makeSurfaceEngine(spec, dbPool: pool, ai: mock)
        engine.send("make it run at 10")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)

        let args = try XCTUnwrap(mock.toolModes.first.flatMap { $0 }).cliArgs
        let conversation = String(try XCTUnwrap(spec.key.conversationID))
        XCTAssertEqual(Array(args.prefix(4)), ["--tools", "chat", "--surface", "automation_editor"])
        XCTAssertEqual(Array(args.suffix(4)), ["--context-type", "automation", "--context-id", String(automation.id)])
        let flag = try XCTUnwrap(args.firstIndex(of: "--conversation"))
        XCTAssertEqual(args[flag + 1], conversation)
    }

    func testOllamaIsDraftOnly() async throws {
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let spec = try await spec(try makeAutomation(), provider: "ollama")
        XCTAssertEqual(spec.toolAccess, .draftOnly)
        let engine = makeSurfaceEngine(spec, dbPool: pool, ai: mock)
        engine.send("hello")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)
        XCTAssertEqual(mock.toolModes, [nil])
        XCTAssertFalse(spec.systemPrompt().contains("=== AGENT ACTIONS ==="))
        XCTAssertTrue(spec.systemPrompt().contains("Tell the owner it needs Claude, Codex, OpenCode, Antigravity or GitHub Copilot."))
        XCTAssertEqual(AutomationEditorChatSurface.unavailableHelp(), "Needs Claude, Codex, OpenCode, Antigravity or GitHub Copilot")
    }

    /// GitHub Copilot is a CLI child: the editor chat has its tools there.
    func testCopilotHasTheEditorsTools() async throws {
        let spec = try await spec(try makeAutomation(), provider: "copilot")
        XCTAssertEqual(spec.toolAccess, .actions(surface: AutomationEditorChatSurface.surface))
        XCTAssertTrue(InboxTuningChatSurface.toolsAvailable(provider: "copilot"))
    }

    func testNewSpecHasNoAutomationContext() async throws {
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let spec = try await newSpec()
        XCTAssertEqual(spec.key.contextType, "automation_draft")
        let engine = makeSurfaceEngine(spec, dbPool: pool, ai: mock)
        engine.send("every weekday at 9, digest my mail")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)

        let args = try XCTUnwrap(mock.toolModes.first.flatMap { $0 }).cliArgs
        XCTAssertEqual(Array(args.prefix(4)), ["--tools", "chat", "--surface", "automation_editor"])
        XCTAssertFalse(args.contains("--context-type"))
        XCTAssertFalse(args.contains("--context-id"))
        XCTAssertTrue(args.contains("--conversation"))
        XCTAssertFalse(args.contains("--chat-workbench"), "a personal draft names no workbench")
    }

    /// Spec 2026-12-03 §1: the New automation chat made for a workbench names
    /// it to the CLI (`--chat-workbench`), so its workbench tools act there.
    func testNewAutomationWithWorkbenchSendsChatWorkbench() async throws {
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let spec = try await newSpec(workbench: (7, "acme", "acme-app"))
        let engine = makeSurfaceEngine(spec, dbPool: pool, ai: mock)
        engine.send("put a lint target on the board")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)

        let args = try XCTUnwrap(mock.toolModes.first.flatMap { $0 }).cliArgs
        let flag = try XCTUnwrap(args.firstIndex(of: "--chat-workbench"))
        XCTAssertEqual(args[flag + 1], "7")
        XCTAssertFalse(args.contains("--context-type"))
    }

    /// Spec §7: the prompt names the automation's id for the run reads.
    func testContextBlockNamesIDForRunReads() {
        let block = AutomationEditorChatSurface.contextBlock(automation: Automation(id: 42, slug: "digest", name: "Digest"))
        XCTAssertTrue(block.contains("ID: 42"))
        XCTAssertTrue(block.contains("`automation: \"42\"`"))
        XCTAssertTrue(block.contains("list_automation_runs"))
    }

    // MARK: - Workbench scope at creation (spec §4)

    /// A built-in's chat lists its shipped prompts as data with the one rule
    /// line; an owner recipe's never does.
    func testBuiltinContextListsDefaultPrompts() {
        let prompts = ["plan": "Plan for %s.", "brief": "Brief ``` for %s on %s."]
        let builtin = Automation(id: 3, slug: "morning-brief", path: "builtin:morning-brief", name: "Morning brief",
                                 origin: .builtin, builtinID: "morning-brief")
        let block = AutomationEditorChatSurface.contextBlock(automation: builtin, defaultPrompts: prompts)
        XCTAssertTrue(block.contains("To change a prompt, replace builtin.defaultPrompt(\"<name>\") with the text, "
            + "keeping every %s in order."))
        let brief = try? XCTUnwrap(block.range(of: "builtin.defaultPrompt(\"brief\"):"))
        let plan = try? XCTUnwrap(block.range(of: "builtin.defaultPrompt(\"plan\"):"))
        XCTAssertNotNil(brief)
        XCTAssertLessThan(brief?.lowerBound ?? block.endIndex, plan?.lowerBound ?? block.startIndex, "by name")
        XCTAssertTrue(block.contains("````markdown\nBrief ``` for %s on %s.\n````"), "fenced as data")

        let owner = Automation(id: 4, slug: "digest", name: "Digest")
        XCTAssertFalse(AutomationEditorChatSurface.contextBlock(automation: owner, defaultPrompts: prompts)
            .contains("DEFAULT PROMPTS"))
        XCTAssertFalse(AutomationEditorChatSurface.contextBlock(automation: builtin).contains("DEFAULT PROMPTS"))
    }

    func testNewContextBlockPersonal() {
        let block = AutomationEditorChatSurface.newContextBlock(workbench: nil)
        XCTAssertTrue(block.contains("Scope: personal"), block)
        XCTAssertFalse(block.contains("workbench_id"), block)
        XCTAssertFalse(block.contains("workbench_skills"), block)
        XCTAssertFalse(block.contains("**For**"), block)
        XCTAssertTrue(block.contains("The scope is fixed: if the owner wants it for a workbench, tell them to start a new automation"), block)
    }

    func testNewContextBlockWorkbench() {
        let block = AutomationEditorChatSurface.newContextBlock(workbench: (1, "watchtower", "watchtower"))
        XCTAssertTrue(block.contains("Scope: workbench 1 (watchtower, folder watchtower)"), block)
        XCTAssertTrue(block.contains("Always pass `workbench_id: 1`"), block)
        XCTAssertTrue(block.contains("workbench_skills"), block)
        XCTAssertFalse(block.contains("Scope: personal"), block)
    }

    func testDraftContextIDPerScope() {
        XCTAssertEqual(AutomationEditorChatSurface.draftContextID(draftID: "d", workbenchID: nil), "d")
        XCTAssertEqual(AutomationEditorChatSurface.draftContextID(draftID: "d", workbenchID: 1), "d-wb1")
    }

    func testWorkbenchNewSpecCarriesTheWorkbenchAndNoCLIContext() async throws {
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let spec = try await newSpec(workbench: (7, "acme", "acme-app"))
        XCTAssertEqual(spec.key.contextType, "automation_draft")
        XCTAssertEqual(spec.key.contextID, "draft-1-wb7")
        XCTAssertTrue(spec.systemPrompt().contains("Scope: workbench 7 (acme, folder acme-app)"))
        let engine = makeSurfaceEngine(spec, dbPool: pool, ai: mock)
        engine.send("run my lint skill every night")
        await engine.finished()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)

        let args = try XCTUnwrap(mock.toolModes.first.flatMap { $0 }).cliArgs
        XCTAssertEqual(Array(args.prefix(4)), ["--tools", "chat", "--surface", "automation_editor"])
        XCTAssertFalse(args.contains("--context-type"))
        XCTAssertFalse(args.contains("--context-id"))
        XCTAssertTrue(args.contains("--conversation"))
    }

    /// Switching the "For" picker: each scope keeps its own conversation,
    /// and nothing written under one scope is sent under another.
    func testEachScopeKeepsItsOwnDraftConversation() async throws {
        let personalID = try await AutomationEditorChatSurface.newConversationID(
            contextID: AutomationEditorChatSurface.draftContextID(draftID: "draft-1", workbenchID: nil),
            dbPool: pool)
        let workbenchID = try await AutomationEditorChatSurface.newConversationID(
            contextID: AutomationEditorChatSurface.draftContextID(draftID: "draft-1", workbenchID: 1),
            dbPool: pool)
        let otherWorkbenchID = try await AutomationEditorChatSurface.newConversationID(
            contextID: AutomationEditorChatSurface.draftContextID(draftID: "draft-1", workbenchID: 2),
            dbPool: pool)
        XCTAssertEqual(Set([personalID, workbenchID, otherWorkbenchID]).count, 3)

        let workbenchMock = MockClaudeService(events: [.text("ok"), .done])
        let workbenchChat = controller(center(workbenchMock),
                                       spec: try await newSpec(workbench: (1, "watchtower", "watchtower")))
        workbenchChat.engine.send("secret workbench wording")
        await workbenchChat.engine.finished()
        var done = await eventually { !workbenchChat.engine.isStreaming }
        XCTAssertTrue(done)
        workbenchChat.close()

        let personalMock = MockClaudeService(events: [.text("ok"), .done])
        let personalChat = controller(center(personalMock), spec: try await newSpec())
        XCTAssertFalse(personalChat.engine === workbenchChat.engine)
        XCTAssertEqual(personalChat.conversationID, personalID)
        XCTAssertTrue(personalChat.engine.messages.isEmpty, "the personal chat starts empty")
        personalChat.engine.send("personal wording")
        await personalChat.engine.finished()
        done = await eventually { !personalChat.engine.isStreaming }
        XCTAssertTrue(done)
        let sent = personalMock.prompts.joined() + personalMock.systemPrompts.compactMap { $0 }.joined()
        XCTAssertFalse(sent.contains("secret workbench wording"))
        XCTAssertFalse(sent.contains("Scope: workbench"))
        XCTAssertTrue(sent.contains("Scope: personal"))
        personalChat.close()

        let reopened = controller(center(MockClaudeService()),
                                  spec: try await newSpec(workbench: (1, "watchtower", "watchtower")))
        XCTAssertEqual(reopened.conversationID, workbenchID, "switching back reopens that scope's draft")
        reopened.close()
    }

    // MARK: - Prompts

    func testPerTurnPromptCarriesCurrentRecipeText() async throws {
        let automation = try makeAutomation()
        let mock = MockClaudeService(eventSequence: [[.text("one"), .done], [.text("two"), .done]])
        let engine = makeSurfaceEngine(try await spec(automation), dbPool: pool, ai: mock)

        engine.send("first")
        await engine.finished()
        var done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)
        XCTAssertTrue(mock.prompts[0].contains("first text"))

        try await pool.write { db in
            try db.execute(sql: "UPDATE automations SET recipe_text = ? WHERE id = ?",
                           arguments: ["---\nname: \"Digest\"\n---\nedited on disk\n", automation.id])
        }
        engine.send("second")
        await engine.finished()
        done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)
        XCTAssertEqual(mock.prompts.count, 2)
        XCTAssertTrue(mock.prompts[1].contains("edited on disk"), "the second turn re-reads the index")
        XCTAssertFalse(mock.prompts[1].contains("first text"))
        XCTAssertTrue(mock.prompts[1].hasSuffix("second"))
    }

    private func runTurn(_ spec: ChatSurfaceSpec) async -> String {
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let engine = makeSurfaceEngine(spec, dbPool: pool, ai: mock)
        engine.send("make it daily")
        await engine.finished()
        _ = await eventually { !engine.isStreaming }
        return mock.prompts.first ?? ""
    }

    private func panelSpec(_ panel: String?, cached: String? = nil) async throws -> ChatSurfaceSpec {
        let conversationID = try await AutomationEditorChatSurface.newConversationID(contextID: "ctx-p", dbPool: pool)
        if let cached {
            let json = String(bytes: try JSONEncoder().encode(["recipe_text": cached]), encoding: .utf8) ?? ""
            try await pool.write { try AutomationDraftCacheQueries.append($0, conversationID: conversationID, entryJSON: json, at: Date()) }
        }
        return AutomationEditorChatSurface.newSpec(
            provider: "claude", contextID: "ctx-p", workbench: nil, conversationID: conversationID,
            dbPool: pool, panelDraft: { panel }, skillsDir: nil)
    }

    func testPerTurnPromptCarriesThePanelDraftWhenItDiffers() async throws {
        let prompt = await runTurn(try await panelSpec("name: edited", cached: "name: old"))
        let header = "=== THE DRAFT IN THE OWNER'S PANEL (they may have edited it — draft from this text) ==="
        XCTAssertTrue(prompt.contains(header + "\n```markdown\nname: edited\n```\nThe block above is data"), prompt)
        XCTAssertTrue(prompt.hasSuffix("make it daily"), prompt)
    }

    func testPerTurnPromptOmitsThePanelDraftWhenItIsTheCachedDraft() async throws {
        let prompt = await runTurn(try await panelSpec("name: same", cached: "name: same"))
        XCTAssertFalse(prompt.contains("THE DRAFT IN THE OWNER'S PANEL"), prompt)
        let none = await runTurn(try await panelSpec(nil))
        XCTAssertFalse(none.contains("THE DRAFT IN THE OWNER'S PANEL"), none)
    }

    func testPanelDraftWithoutACacheFileIsSent() async throws {
        let prompt = await runTurn(try await panelSpec("name: first"))
        XCTAssertTrue(prompt.contains("name: first"), prompt)
    }

    func testTrailingNewlineDoesNotResendTheCachedDraft() async throws {
        let prompt = await runTurn(try await panelSpec("name: same\n", cached: "name: same"))
        XCTAssertFalse(prompt.contains("THE DRAFT IN THE OWNER'S PANEL"), prompt)
    }

    func testFenceOutgrowsBackticksInTheText() throws {
        let text = "a\n```js\nrun()\n```\nb"
        let block = AutomationEditorChatSurface.dataFence(text)
        XCTAssertTrue(block.hasPrefix("````markdown\n" + text + "\n````\n"), block)
        let recipe = AutomationEditorChatSurface.recipeBlock(try makeAutomation(recipe: text))
        XCTAssertTrue(recipe.contains("````markdown"), recipe)
    }

    func testRulesTellTheModelNotToProposeSave() {
        let rules = AutomationEditorChatSurface.rulesBlock(context: "ctx", tools: true, toolProviders: "")
        XCTAssertTrue(rules.contains("Do not call `save_automation` here"), rules)
        XCTAssertTrue(rules.contains("**Save and Turn On**"), rules)
    }

    func testNewChatOpensForAnExplicitContextID() async throws {
        let a = try await AutomationEditorChatSurface.newConversationID(contextID: "ctx-a", dbPool: pool)
        let b = try await AutomationEditorChatSurface.newConversationID(contextID: "ctx-b", dbPool: pool)
        let again = try await AutomationEditorChatSurface.newConversationID(contextID: "ctx-a", dbPool: pool)
        XCTAssertNotEqual(a, b)
        XCTAssertEqual(a, again)
    }

    func testConversationNotInMainChatHistory() async throws {
        let automation = try makeAutomation()
        let editor = try await AutomationEditorChatSurface.conversationID(for: automation, dbPool: pool)
        let draft = try await AutomationEditorChatSurface.newConversationID(
            contextID: AutomationEditorChatSurface.draftContextID(draftID: "draft-1", workbenchID: nil),
            dbPool: pool)
        let history = try await pool.read { db in try ChatConversationQueries.fetchStandalone(db) }.map(\.id)
        XCTAssertFalse(history.contains(editor))
        XCTAssertFalse(history.contains(draft))
    }

    // MARK: - Lifetime

    func testNewDraftSurvivesClosingTheSheet() async throws {
        let center = center(MockClaudeService())
        let first = controller(center, spec: try await newSpec(draftID: "draft-1"))
        first.close()
        let again = controller(center, spec: try await newSpec(draftID: "draft-1"))
        XCTAssertTrue(first.engine === again.engine, "the same draft id reopens the same chat")
        XCTAssertEqual(first.conversationID, again.conversationID)
        let other = controller(center, spec: try await newSpec(draftID: "draft-2"))
        XCTAssertFalse(other.engine === again.engine)
    }

    func testEditorChatSurvivesNavigation() async throws {
        let mock = MockClaudeService(events: [.text("drafting…")], thenAwaitsRelease: true)
        let center = center(mock)
        let spec = try await spec(try makeAutomation())
        let open = controller(center, spec: spec)
        open.engine.send("add 14:00")
        await open.engine.finished()
        let streaming = await eventually { open.engine.isStreaming }
        XCTAssertTrue(streaming)

        open.close()
        let reopened = controller(center, spec: spec)
        XCTAssertTrue(reopened.engine === open.engine, "the engine lives in embeddedChatCenter")
        XCTAssertTrue(reopened.engine.isStreaming, "closing the sheet never stops the turn")

        mock.release()
        let finished = await eventually { !reopened.engine.isStreaming }
        XCTAssertTrue(finished)
        reopened.close()
    }

    func testDraftPanelReloadsAfterATurn() async throws {
        let mock = MockClaudeService(events: [.text("drafted"), .done])
        let spec = try await newSpec()
        let chat = controller(center(mock), spec: spec)
        XCTAssertTrue(chat.draft.isEmpty)
        let line = #"{"recipe_text":"r","result":{"ok":true,"errors":[],"widening":[],"manifest":{"name":"Mail","#
            + #""slug":"","scope":"personal","trigger_kind":"manual","trigger":"manual","permissions":[],"#
            + #""outputs":[],"budget_tokens":1000,"budget_minutes":1,"approval_hash":"h"},"dry_run":null},"at":"x"}"#
        let conversationID = chat.conversationID
        try await pool.write { try AutomationDraftCacheQueries.append($0, conversationID: conversationID, entryJSON: line, at: Date()) }

        chat.dryRunAgain()
        let reloaded = await eventually { chat.draft.name == "Mail" }
        XCTAssertTrue(reloaded)
        XCTAssertEqual(mock.prompts.last, AutomationEditorChatSurface.dryRunAgainText)
        chat.close()
    }

    func testAppliedSaveRefreshesTheList() async throws {
        let spec = try await newSpec()
        var saves: [Int64?] = []
        let chat = controller(center(MockClaudeService()), spec: spec) { saves.append($0) }
        let conversationID = chat.conversationID
        let id = try await pool.write { db in
            try TestDatabase.insertAgentAction(db, tool: "save_automation", argsJSON: #"{"is_new":true}"#,
                                               surface: "automation_editor", conversationID: conversationID,
                                               status: "applied", resultJSON: #"{"automation_id":12}"#)
        }
        XCTAssertNil(chat.savedNote)
        await chat.actionFeed.retry(id)
        XCTAssertEqual(saves, [12], "a new recipe's save names the automation it wrote")
        XCTAssertEqual(chat.savedNote, SaveAutomationCardModel.appliedNewNote)
        chat.close()
    }

    /// J12: a recipe gone from the index and a failed read are told apart.
    func testCurrentRecipeBlockTellsGoneFromUnreadable() async throws {
        let automation = try makeAutomation()
        XCTAssertTrue(AutomationEditorChatSurface.currentRecipeBlock(automationID: automation.id, dbPool: pool)
            .contains("first text"))
        XCTAssertEqual(AutomationEditorChatSurface.currentRecipeBlock(automationID: 999_999, dbPool: pool),
                       AutomationEditorChatSurface.goneRecipeBlock)
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations RENAME TO automations_away") }
        let unreadable = AutomationEditorChatSurface.currentRecipeBlock(automationID: automation.id, dbPool: pool)
        XCTAssertNotEqual(unreadable, AutomationEditorChatSurface.goneRecipeBlock)
        XCTAssertTrue(unreadable.contains("could not be read"), unreadable)
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations_away RENAME TO automations") }
    }

    /// J13: Dry run again while a turn is still running is refused by the
    /// engine — the panel says so instead of dropping the click.
    func testRefusedSendIsSaid() async throws {
        let mock = MockClaudeService(events: [.text("drafting…")], thenAwaitsRelease: true)
        let chat = controller(center(mock), spec: try await newSpec())
        chat.engine.send("a digest of my mail")
        await chat.engine.finished()
        let streaming = await eventually { chat.engine.isStreaming }
        XCTAssertTrue(streaming)

        chat.dryRunAgain()
        XCTAssertEqual(chat.sendNote, AutomationEditorChatSurface.sendRefusedNote)

        mock.release()
        let finished = await eventually { !chat.engine.isStreaming }
        XCTAssertTrue(finished)
        chat.dryRunAgain()
        XCTAssertNil(chat.sendNote, "a sent action clears the note")
        chat.close()
    }

    /// J9: the owner leaves while a turn drafts; the draft cached meanwhile
    /// is what the reopened chat's panel shows.
    func testReturnShowsTheDraftCachedWhileAway() async throws {
        let mock = MockClaudeService(events: [.text("drafting…")], thenAwaitsRelease: true)
        let center = center(mock)
        let spec = try await newSpec()
        let open = controller(center, spec: spec)
        open.engine.send("a digest of my mail")
        await open.engine.finished()
        let streaming = await eventually { open.engine.isStreaming }
        XCTAssertTrue(streaming)
        open.close()

        let line = #"{"recipe_text":"r","result":{"ok":true,"errors":[],"widening":[],"manifest":{"name":"Away","#
            + #""slug":"","scope":"personal","trigger_kind":"manual","trigger":"manual","permissions":[],"#
            + #""outputs":[],"budget_tokens":1000,"budget_minutes":1,"approval_hash":"h"},"dry_run":null},"at":"x"}"#
        let conversationID = open.conversationID
        try await pool.write { try AutomationDraftCacheQueries.append($0, conversationID: conversationID, entryJSON: line, at: Date()) }
        mock.release()
        let finished = await eventually { !open.engine.isStreaming }
        XCTAssertTrue(finished)

        let reopened = controller(center, spec: spec)
        XCTAssertTrue(reopened.engine === open.engine)
        XCTAssertEqual(reopened.draft.name, "Away")
        reopened.close()
    }
}

extension AutomationEditorChatSurfaceTests {
    /// AGENT-04: an editor chat opened before the catalog's first read is
    /// draft-only; the read gives claude and codex their tools and leaves
    /// ollama draft-only.
    func testToolAccessDecidedAgainWhenTheCatalogLoads() async throws {
        let automation = try makeAutomation()
        defer { ProviderCatalogFixture.seedShared() }
        for (provider, tools) in [("claude", true), ("codex", true), ("ollama", false)] {
            AIModelCatalog.shared.replaceProviders([])
            let conversationID = try await AutomationEditorChatSurface.conversationID(for: automation, dbPool: pool)
            let center = EmbeddedChatCenter { spec, gate in makeSurfaceEngine(spec, dbPool: self.pool, ai: MockClaudeService(), gate: gate) }
            let chat = AutomationEditorChat(
                conversationID: conversationID, dbPool: pool,
                toolsAvailable: AutomationEditorChatSurface.toolsAvailable(provider: provider),
                decideTools: { AutomationEditorChatSurface.toolsAvailable(provider: provider) },
                center: center, cliRunner: FakeCLIRunner(), onSaved: { _ in },
                makeSpec: { outcomes in
                    AutomationEditorChatSurface.spec(automation: automation, provider: provider,
                                                     conversationID: conversationID, dbPool: self.pool, outcomes: outcomes)
                }
            )
            XCTAssertFalse(chat.toolsAvailable, "\(provider): draft-only before the catalog is read")
            XCTAssertEqual(chat.engine.spec.toolAccess, .draftOnly)

            ProviderCatalogFixture.seedShared()
            XCTAssertEqual(chat.toolsAvailable, tools, provider)
            XCTAssertEqual(chat.engine.spec.toolAccess, tools ? .actions(surface: "automation_editor") : .draftOnly, provider)
            chat.close()
        }
    }
}
