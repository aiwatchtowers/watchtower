import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

final class RecipeGitStatusTests: XCTestCase {
    /// The files Go's own tests pin `git-status` and `--compare` to.
    private static func goFixture(_ name: String) throws -> Data {
        let path = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()              // repo root
            .appendingPathComponent("internal/automations/gitpush/testdata/\(name)")
        return try Data(contentsOf: path)
    }

    private func recipes(_ data: Data) async throws -> [String: RecipeGitStatus] {
        let all = try await AutomationsCLI(runner: FakeCLIRunner(stdout: data)).gitStatus()
        return Dictionary(uniqueKeysWithValues: all.map { (($0.path as NSString).lastPathComponent, $0) })
    }

    func testSyncedDecodes() throws {
        func synced(_ field: String) throws -> Bool {
            try JSONDecoder().decode(RecipeGitStatus.self, from: Data(#"{"path":"/w/a.md","state":"pushed"\#(field)}"#.utf8)).synced
        }
        XCTAssertFalse(try synced(#","synced":false"#))
        XCTAssertTrue(try synced(#","synced":true"#))
        XCTAssertTrue(try synced(""), "an older CLI does not say")
    }

    func testDecodesGosSample() async throws {
        let all = try await recipes(try Self.goFixture("git-status.json"))
        XCTAssertEqual(Set(all.keys), ["conflict.md", "edited.md", "mail.md", "on-main.md", "refused.md", "removed.md"])

        let conflict = try XCTUnwrap(all["conflict.md"])
        XCTAssertEqual(conflict.id, "/work/acme-app/.watchtower/automations/conflict.md")
        XCTAssertEqual(conflict.state, .conflict)
        XCTAssertEqual(conflict.op, "write")
        XCTAssertEqual(conflict.generation, 1)
        XCTAssertEqual(conflict.automationID, 6)
        XCTAssertEqual(conflict.workbenchID, 1)
        XCTAssertEqual(conflict.folderID, 1)
        XCTAssertEqual(conflict.folderName, "acme-app")
        XCTAssertEqual(conflict.mainBranch, "main")
        XCTAssertEqual(conflict.line, "In Git · differs from main")
        XCTAssertEqual(conflict.banner?.title, "Also changed on main")
        XCTAssertEqual(conflict.banner?.buttons, [.compare])
        XCTAssertTrue(conflict.needsNotice)
        XCTAssertFalse(conflict.deleted)

        let edited = try XCTUnwrap(all["edited.md"])
        XCTAssertEqual(edited.state, .none)
        XCTAssertEqual(edited.generation, 0)
        XCTAssertEqual(edited.banner?.buttons, [.review])
        XCTAssertTrue(edited.confirmPushes)
        XCTAssertFalse(edited.needsNotice)

        XCTAssertEqual(all["mail.md"]?.state, .pending)
        XCTAssertNil(try XCTUnwrap(all["mail.md"]).banner)
        XCTAssertEqual(all["refused.md"]?.banner?.text, "The repository's check said:\nrefused.md:3: email address")

        let removed = try XCTUnwrap(all["removed.md"])
        XCTAssertTrue(removed.deleted)
        XCTAssertEqual(removed.op, "delete")
        XCTAssertEqual(removed.automationID, 0)
        XCTAssertEqual(removed.name, "removed")
        XCTAssertEqual(removed.banner?.buttons, [.restore, .tryAgain])
    }

    func testDecodesGosComparison() async throws {
        let runner = FakeCLIRunner(stdout: try Self.goFixture("compare.json"))
        let got = try await AutomationsCLI(runner: runner).comparison(path: "/w/a.md")
        XCTAssertEqual(got.mainBlob, "86932a8b66ffeb387958ac12ca8064227499a76a")
        XCTAssertEqual(got.generation, 2)
        XCTAssertTrue(try XCTUnwrap(got.mainText).contains("one"))
        XCTAssertTrue(try XCTUnwrap(got.mineText).contains("two"))

        let none = #"{"main_text":null,"mine_text":null,"main_blob":"","generation":4}"#
        let gone = try await AutomationsCLI(runner: FakeCLIRunner(stdout: Data(none.utf8))).comparison(path: "/w/a.md")
        XCTAssertNil(gone.mainText)
        XCTAssertNil(gone.mineText)
        XCTAssertEqual(gone.mainBlob, "")
    }

    /// A newer CLI: its state is kept as it came, its button is left out, and
    /// every other recipe still reads.
    func testKeepsAnUnknownStateAndDropsAnUnknownButton() async throws {
        let json = #"{"recipes":[{"path":"/w/a.md","state":"parked","extra":1,"#
            + #""banner":{"title":"T","text":"x","tooltip":"","buttons":["edit","teleport","review"]}},{"path":"/w/b.md"}]}"#
        let all = try await recipes(Data(json.utf8))
        XCTAssertEqual(all["a.md"]?.state.rawValue, "parked")
        XCTAssertEqual(all["a.md"]?.banner?.buttons, [.edit, .review])
        XCTAssertEqual(all["b.md"]?.state, AutomationPushState.none)
    }

    // MARK: - The queue

    func testAQueueRowIsDue() throws {
        let now = try XCTUnwrap(AutomationDates.parse("2026-10-01T09:00:00Z"))
        func due(_ state: String, synced: Bool = false, next: String? = nil) throws -> Bool {
            let row = Row([
                "path": "/w/a.md", "op": "write", "state": state, "generation": 1, "synced": synced, "detail": "",
                "next_attempt_at": next, "queued_at": "2026-10-01T08:00:00Z"
            ] as [String: (any DatabaseValueConvertible)?])
            return try AutomationPushRow(row: row).isDue(at: now)
        }
        XCTAssertTrue(try due("pending"))
        XCTAssertTrue(try due("waiting_network"))
        XCTAssertTrue(try due("waiting_network", next: "2026-10-01T09:00:00Z"), "its moment has come")
        XCTAssertFalse(try due("waiting_network", next: "2026-10-01T09:00:01Z"))
        XCTAssertTrue(try due("pushed"), "the folder is not in step yet")
        XCTAssertTrue(try due("idle"))
        XCTAssertFalse(try due("pushed", synced: true))
        XCTAssertFalse(try due("idle", synced: true))
        for state in ["refused_hook", "conflict", "refused_remote", "refused_setup", "parked"] {
            XCTAssertFalse(try due(state), state)
        }
    }

    func testSnapshotReadsTheQueueAndTheWorkbenchRecipes() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let recipe = "/tmp/acme/.watchtower/automations/1-digest.md"
        let got = try await pool.write { db in
            let workbench = try TestDatabase.insertWorkbench(db)
            try TestDatabase.insertAutomation(db, workbenchID: workbench)
            try TestDatabase.insertAutomation(db, slug: "own")
            try TestDatabase.insertAutomation(db, slug: "gone", removedAt: "2026-10-01T09:00:00Z", workbenchID: workbench)
            try db.execute(sql: "UPDATE automations SET content_hash = 'c1'")
            try db.execute(sql: """
                INSERT INTO automation_pushes (path, workbench_id, op, recipe_text, state, generation, queued_at, updated_at)
                VALUES (?, ?, 'write', 't', 'conflict', 3, '2026-10-01T09:00:00Z', '2026-10-01T09:00:00Z')
                """, arguments: [recipe, workbench])
            return try AutomationPushQueries.fetchSnapshot(db)
        }
        XCTAssertEqual(got.rows.map(\.path), [recipe])
        XCTAssertEqual(got.rows.first?.state, .conflict)
        XCTAssertEqual(got.rows.first?.generation, 3)
        XCTAssertEqual(got.contentHashes, [recipe: "c1"], "personal and removed recipes are not in a repository")
    }

    /// A database Go has not brought up to date yet has nothing queued: the
    /// poll must not show that as an error every 3 s.
    func testNoQueueTableIsAnEmptyQueue() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let got = try await pool.write { db in
            let workbench = try TestDatabase.insertWorkbench(db)
            try TestDatabase.insertAutomation(db, workbenchID: workbench)
            try db.execute(sql: "DROP TABLE automation_pushes")
            return try AutomationPushQueries.fetchSnapshot(db)
        }
        XCTAssertEqual(got.rows, [])
        XCTAssertEqual(got.contentHashes.count, 1)
    }
}
