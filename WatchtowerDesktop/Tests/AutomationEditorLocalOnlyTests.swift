import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// On This Mac Only in the recipe editor's chat: a watch recipe with an
/// instruction of unknown origin may quote a ticked source, so neither the saved
/// recipe nor the panel's draft goes to a model elsewhere (Go: `get_automation`).
@MainActor
final class AutomationEditorLocalOnlyTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath = ""

    private static let clean = "---\nname: Refund\n---\nMARK-instruction\n"
    private static let marked = "---\nname: Refund\ninstruction_origin: unknown\n---\nMARK-instruction\n"
    private static let off = "ai:\n  provider: claude\n"

    private var pool: DatabasePool { dbManager.dbPool }

    override func setUp() async throws {
        try await super.setUp()
        ProviderCatalogFixture.seedShared()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private func automation(_ recipe: String, ranWith snapshot: String? = nil, trigger: String = "sync") throws -> Automation {
        try pool.write { db in
            let id = try TestDatabase.insertAutomation(db, slug: "watch-1", name: "Refund")
            try db.execute(sql: "UPDATE automations SET recipe_text = ? WHERE id = ?", arguments: [recipe, id])
            if let snapshot {
                let run = try TestDatabase.insertAutomationRun(db, automationID: id, trigger: trigger)
                try db.execute(sql: "UPDATE automation_runs SET recipe_snapshot = ?, recipe_hash = 'r1' WHERE id = ?",
                               arguments: [snapshot, run])
            }
            return try XCTUnwrap(try AutomationQueries.fetchAutomation(db, id: id))
        }
    }

    private func spec(_ automation: Automation, panel: String? = nil) async throws -> ChatSurfaceSpec {
        let conversationID = try await AutomationEditorChatSurface.conversationID(for: automation, dbPool: pool)
        return AutomationEditorChatSurface.spec(automation: automation, provider: "claude", conversationID: conversationID,
                                                dbPool: pool, panelDraft: { panel }, skillsDir: nil)
    }

    private func newSpec(panel: String) async throws -> ChatSurfaceSpec {
        let conversationID = try await AutomationEditorChatSurface.newConversationID(contextID: "ctx", dbPool: pool)
        return AutomationEditorChatSurface.newSpec(provider: "claude", contextID: "ctx", workbench: nil, conversationID: conversationID,
                                                   dbPool: pool, panelDraft: { panel }, skillsDir: nil)
    }

    private func prompt(_ spec: ChatSurfaceSpec, elsewhere: Bool = true) -> String {
        spec.turnPrompt(ChatTurnInput(text: "Explain it", previousOwnerMessageAt: nil, turnID: "t1", leavesOutLocalText: elsewhere))
    }

    private let notice = LocalOnlySettings.notice([.meetings])
    private let recipeHeader = "=== CURRENT RECIPE (as saved now — re-read every turn) ===\n"
    private let panelHeader = "=== THE DRAFT IN THE OWNER'S PANEL (they may have edited it — draft from this text) ===\n"

    /// Both blocks at once: the panel holds the recipe with one more line.
    func testBothBlocks() async throws {
        for (name, recipe, snapshot, hidden) in [
            ("marked now", Self.marked, nil, true),
            ("marked in an earlier run only", Self.clean, Self.marked, true),
            ("never marked", Self.clean, Self.clean, false),
            ("never marked and never ran", Self.clean, nil, false)
        ] as [(String, String, String?, Bool)] {
            let spec = try await spec(try automation(recipe, ranWith: snapshot), panel: recipe + "edited\n")

            let ticked = try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("meetings")) { _ in prompt(spec) }
            XCTAssertEqual(ticked.contains("MARK-instruction"), !hidden, "\(name): \(ticked)")
            XCTAssertEqual(ticked.contains(recipeHeader + notice), hidden, "\(name): \(ticked)")
            XCTAssertEqual(ticked.contains(panelHeader + notice), hidden, "\(name): \(ticked)")
            XCTAssertTrue(ticked.hasSuffix("Explain it"), name)

            let unticked = try LocalOnlyConfigFile.with(Self.off) { _ in prompt(spec, elsewhere: false) }
            XCTAssertEqual(unticked.components(separatedBy: "MARK-instruction").count, 3, "\(name): \(unticked)")
            try await pool.write { db in try db.execute(sql: "DELETE FROM automations") }
        }
    }

    /// The mark dropped in the panel is still in the saved recipe, and a dry run
    /// is no run (Go: `AutomationRunSnapshots`).
    func testThePanelFollowsTheSavedRecipe() async throws {
        let dropped = try await spec(try automation(Self.marked), panel: Self.clean)
        let ticked = try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("meetings")) { _ in prompt(dropped) }
        XCTAssertFalse(ticked.contains("MARK-instruction"), ticked)

        try await pool.write { db in try db.execute(sql: "DELETE FROM automations") }
        let dryRun = try await spec(try automation(Self.clean, ranWith: Self.marked, trigger: "dry_run"))
        let shown = try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("meetings")) { _ in prompt(dryRun) }
        XCTAssertTrue(shown.contains("MARK-instruction"), shown)
    }

    /// A proposal's Open Draft puts a recipe in a new draft's panel.
    func testANewDraftWithTheMark() async throws {
        for (recipe, hidden) in [(Self.marked, true), (Self.clean, false)] {
            let spec = try await newSpec(panel: recipe)
            let ticked = try LocalOnlyConfigFile.with(LocalOnlyConfigFile.on("meetings")) { _ in prompt(spec) }
            XCTAssertEqual(ticked.contains("MARK-instruction"), !hidden, ticked)
            XCTAssertEqual(ticked.contains(panelHeader + notice), hidden, ticked)
        }
    }

    func testSettingsThatCannotBeReadHideBoth() async throws {
        let spec = try await spec(try automation(Self.marked), panel: Self.marked + "edited\n")
        try LocalOnlyConfigFile.afterTheSwitchWasOn("meetings") { state in
            let sent = prompt(spec)
            XCTAssertFalse(sent.contains("MARK-instruction"), "\(state): \(sent)")
            XCTAssertTrue(sent.contains(LocalOnlySettings.notice(LocalOnlySettings.Source.allCases)), "\(state): \(sent)")
        }
    }

    /// Through the engine: a model on this Mac still reads the recipe.
    func testOnlyAModelElsewhereGetsTheNotice() async throws {
        let spec = try await spec(try automation(Self.marked))
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("local-only-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        try LocalOnlyConfigFile.write(LocalOnlyConfigFile.on("meetings"), to: path)
        for (provider, hidden) in [("claude", true), ("ollama", false)] {
            let ai = MockClaudeService(events: [.text("ok"), .done])
            try await LocalOnlySettings.$testConfigPath.withValue(path) {
                let store = DatabaseEmbeddedChatStore(dbPool: pool, writes: .fake(pool),
                                                      conversationID: spec.key.conversationID ?? 0, branches: spec.branches)
                let engine = EmbeddedChatEngine(spec: spec, store: store, aiService: ai, gate: EmbeddedStreamGate(),
                                                currentProvider: { provider }, localOnly: { .current() })
                XCTAssertTrue(engine.send("Explain it"))
                await engine.finished()
            }
            let sent = try XCTUnwrap(ai.prompts.last)
            XCTAssertEqual(sent.contains("MARK-instruction"), !hidden, "\(provider): \(sent)")
        }
    }
}
