import ChatUI
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// The Watchman goal chat's model pill (#3014 D-M3, D11): Auto and the providers that run the tool child, a pick
/// written with `chat.set_model` at once, the chat's row read back so a phone pick shows here, and a pick that could
/// not be stored keeps the old one shown with its line.
@MainActor
final class WatchmanModelPillTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() async throws {
        try await super.setUp()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (1, 'Ship the cache layer', 'watchman_goal', '4', '2026-12-10T08:00:00Z', '2026-12-10T08:00:00Z')
                """)
        }
    }

    override func tearDown() async throws {
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private var pool: DatabasePool { dbManager.dbPool }

    private func pill() -> (WatchmanModelPill, FakeChatTower) {
        let (writes, tower) = FakeChatTower.writes(pool)
        let catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        return (WatchmanModelPill(conversationID: 1, dbPool: pool, writes: writes, catalog: catalog), tower)
    }

    private func stored() throws -> [String?] {
        try pool.read { db in
            let row = try Row.fetchOne(db, sql: "SELECT provider, model FROM chat_conversations WHERE id = 1")
            return [row?["provider"], row?["model"]]
        }
    }

    private func item(_ pick: ChatRoutingMenuItem.Pick) -> ChatRoutingMenuItem {
        ChatRoutingMenuItem(label: "", pick: pick)
    }

    /// The fixture catalog holds Claude and Codex (`cli`) and Ollama (`http`): the pill offers Auto and the two CLI
    /// runtimes, filtered on the kind, never a name.
    func testOffersAutoAndToolRuntimesOnly() {
        let (pill, _) = pill()
        XCTAssertEqual(pill.menu.flatMap(\.items), [
            ChatRoutingMenuItem(label: "Auto", pick: .automatic),
            ChatRoutingMenuItem(label: "Claude", pick: .provider("claude")),
            ChatRoutingMenuItem(label: "Codex", pick: .provider("codex"))
        ])
        XCTAssertEqual(pill.label, "Auto", "a chat with no pick runs Auto")
    }

    /// A pick writes `chat.set_model` at once: a provider with no model (its strong tier), and Auto as provider "",
    /// which Go stores as NULL provider and model.
    func testPickWritesSetModel() async throws {
        let (pill, tower) = pill()
        await pill.pick(item(.provider("codex")))
        let first = try XCTUnwrap(tower.calls(.chatSetModel).last)
        XCTAssertEqual(first["conversation_id"] as? Int, 1)
        XCTAssertEqual(first["provider"] as? String, "codex")
        XCTAssertNil(first["model"], "a provider runs at its strong tier: no model")
        XCTAssertEqual(try stored(), ["codex", nil])
        XCTAssertEqual(pill.label, "Codex")

        await pill.pick(item(.automatic))
        XCTAssertEqual(tower.calls(.chatSetModel).last?["provider"] as? String, "")
        XCTAssertEqual(try stored(), [nil, nil])
        XCTAssertEqual(pill.label, "Auto")
        XCTAssertNil(pill.error)
    }

    /// The pill shows what the row holds: a pick the phone stored (the hub's `tune_turn` routing) shows after the
    /// next read; a provider the catalog no longer offers as a tool runtime shows Auto, as Go runs that turn.
    func testShowsThePickTheRowHolds() async throws {
        let (pill, _) = pill()
        try await pool.write { try $0.execute(sql: "UPDATE chat_conversations SET provider = 'claude', model = 'opus-x' WHERE id = 1") }
        await pill.read()
        XCTAssertEqual(pill.pick, .init(provider: "claude", model: "opus-x"))
        XCTAssertEqual(pill.label, "Claude · opus-x")

        try await pool.write { try $0.execute(sql: "UPDATE chat_conversations SET provider = 'ollama', model = NULL WHERE id = 1") }
        await pill.read()
        XCTAssertEqual(pill.label, "Auto")
    }

    /// A `chat.set_model` that fails (the chat was deleted, the host closed) keeps the old pick shown and shows the
    /// failure's line; the next pick that is stored clears it.
    func testAFailedPickKeepsTheOldPickAndShowsTheLine() async throws {
        let (pill, tower) = pill()
        await pill.pick(item(.provider("claude")))
        tower.refuse(.chatSetModel, with: "This chat no longer exists.")
        await pill.pick(item(.provider("codex")))
        XCTAssertEqual(pill.label, "Claude", "the old pick stays shown")
        XCTAssertEqual(pill.error, WatchmanModelPill.failedPrefix + "This chat no longer exists.")
        XCTAssertFalse(pill.storing)
        XCTAssertEqual(try stored(), ["claude", nil])

        tower.refuse(.chatSetModel, with: nil)
        await pill.pick(item(.provider("codex")))
        XCTAssertNil(pill.error)
        XCTAssertEqual(pill.label, "Codex")
    }
}
