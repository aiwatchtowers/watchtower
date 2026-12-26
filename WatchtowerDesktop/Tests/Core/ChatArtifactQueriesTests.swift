import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore
import WatchtowerChatText

final class ChatArtifactQueriesTests: XCTestCase {
    private var dbQueue: DatabaseQueue!
    private var conversationID: Int64 = 0

    override func setUpWithError() throws {
        dbQueue = try TestDatabase.create()
        conversationID = try dbQueue.write { db in
            try db.execute(sql: "INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 0, 0)")
            return db.lastInsertedRowID
        }
    }

    private func insertAssistantMessage() throws -> Int64 {
        try dbQueue.write { db in
            try db.execute(
                sql: "INSERT INTO chat_messages (conversation_id, role, text, turn_id, created_at) VALUES (?, 'assistant', '', '', 0)",
                arguments: [conversationID])
            return db.lastInsertedRowID
        }
    }

    private func doc(_ content: String, key: String = "q3", meta: [String: String] = [:]) -> ArtifactDraft {
        ArtifactDraft(key: key, kind: "document", title: "Q3", meta: meta, content: content, isComplete: true)
    }

    private func save(_ draft: ArtifactDraft, message: Int64, edited: Bool = false) throws -> ChatArtifact {
        try dbQueue.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: conversationID, messageID: message, draft: draft, edited: edited)
        }
    }

    func testFirstSaveIsVersionOneWithMeta() throws {
        let m1 = try insertAssistantMessage()
        let saved = try save(doc("a", meta: ["language": "go"]), message: m1)
        XCTAssertEqual(saved.version, 1)
        XCTAssertEqual(saved.meta, ["language": "go"])
        XCTAssertFalse(saved.edited)
        XCTAssertEqual(saved.asDraft, doc("a", meta: ["language": "go"]))
    }

    func testResaveFromSameMessageOverwritesInPlace() throws {
        let m1 = try insertAssistantMessage()
        _ = try save(doc("a"), message: m1)
        let again = try save(doc("b"), message: m1)
        XCTAssertEqual(again.version, 1)
        let all = try dbQueue.read { try ChatArtifactQueries.versions($0, conversationID: conversationID, key: "q3") }
        XCTAssertEqual(all.map(\.content), ["b"])
    }

    func testLaterMessageSameKeyIsNewVersion() throws {
        let m1 = try insertAssistantMessage()
        let m2 = try insertAssistantMessage()
        _ = try save(doc("a"), message: m1)
        _ = try save(doc("b"), message: m2)
        let latest = try dbQueue.read { try ChatArtifactQueries.latest($0, conversationID: conversationID, key: "q3") }
        XCTAssertEqual(latest?.version, 2)
        XCTAssertEqual(latest?.content, "b")
        let all = try dbQueue.read { try ChatArtifactQueries.versions($0, conversationID: conversationID, key: "q3") }
        XCTAssertEqual(all.map(\.version), [1, 2])
    }

    func testEditAlwaysInsertsEditedVersion() throws {
        let m1 = try insertAssistantMessage()
        _ = try save(doc("a"), message: m1)
        let edited = try save(doc("a, edited"), message: m1, edited: true)
        XCTAssertEqual(edited.version, 2)
        XCTAssertTrue(edited.edited)
        // A re-persist of the same message after an edit must not clobber the edit.
        let repersist = try save(doc("a"), message: m1)
        XCTAssertEqual(repersist.version, 3)
    }

    func testKeysVersionIndependently() throws {
        let m1 = try insertAssistantMessage()
        _ = try save(doc("a"), message: m1)
        XCTAssertEqual(try save(doc("x", key: "other"), message: m1).version, 1)
    }

    func testPersistArtifactsFromFinalText() throws {
        let m1 = try insertAssistantMessage()
        let text = "Intro\n:::artifact key=\"q3\" kind=\"document\" title=\"Q3\"\nbody\n:::\n:::artifact key=\"t\" kind=\"table\" title=\"T\"\na,b"
        let saved = try dbQueue.write {
            try ChatArtifactQueries.persistArtifacts($0, conversationID: conversationID, messageID: m1, text: text)
        }
        XCTAssertEqual(saved.map(\.artifactKey), ["q3", "t"])
        XCTAssertEqual(saved.last?.content, "a,b", "an unterminated block at turn end is kept")
        let byMessage = try dbQueue.read { try ChatArtifactQueries.versionsByMessage($0, messageIDs: [m1]) }
        XCTAssertEqual(byMessage[m1], ["q3": 1, "t": 1])
    }

    func testDeletingMessageCascades() throws {
        let m1 = try insertAssistantMessage()
        _ = try save(doc("a"), message: m1)
        try dbQueue.write { try $0.execute(sql: "DELETE FROM chat_messages WHERE id = ?", arguments: [m1]) }
        XCTAssertNil(try dbQueue.read { try ChatArtifactQueries.latest($0, conversationID: conversationID, key: "q3") })
    }

    // MARK: - The visible branch

    private struct CurrentCase: Decodable {
        struct Message: Decodable {
            let id: Int64
            let parent: Int64?
            let role: String
        }
        struct Artifact: Decodable {
            let key: String
            let version: Int
            let message: Int64
            let edited: Bool
            let createdAt: Double?

            enum CodingKeys: String, CodingKey {
                case key, version, message, edited
                case createdAt = "created_at"
            }
        }
        struct Want: Decodable {
            let key: String
            let version: Int
        }
        let name: String
        let messages: [Message]
        let leaf: Int64?
        let artifacts: [Artifact]
        let want: [Want]
    }

    private func currentCases() throws -> [CurrentCase] {
        let file = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()  // …/Tests/Core
            .deletingLastPathComponent()  // …/Tests
            .deletingLastPathComponent()  // …/WatchtowerDesktop
            .deletingLastPathComponent()  // the repository
            .appendingPathComponent("internal/db/testdata/current_artifacts_cases.json")
        let cases = try JSONDecoder().decode([CurrentCase].self, from: Data(contentsOf: file))
        XCTAssertEqual(cases.count, 10)
        return cases
    }

    /// The case's chat; each artifact is written one second after the one before it, or at its own time.
    private func insert(_ item: CurrentCase, _ db: Database) throws -> Int64 {
        let conversation = try TestDatabase.insertChatConversation(db)
        for message in item.messages {
            try db.execute(sql: """
                INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, turn_id, created_at)
                VALUES (?, ?, ?, ?, 'x', '', 1)
                """, arguments: [message.id, conversation, message.parent, message.role])
        }
        try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?",
                       arguments: [item.leaf, conversation])
        for (index, artifact) in item.artifacts.enumerated() {
            try db.execute(sql: """
                INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content,
                                            meta_json, edited, created_at)
                VALUES (?, ?, ?, ?, 'document', 'Plan', 'body', '{}', ?, ?)
                """, arguments: [conversation, artifact.message, artifact.key, artifact.version, artifact.edited,
                                 artifact.createdAt ?? Double(index + 1)])
        }
        return conversation
    }

    /// The trees Go reads too (`TestCurrentChatArtifacts_Cases`): the last of `versions` is the current version.
    func testCurrentVersionCases() throws {
        for item in try currentCases() {
            let queue = try TestDatabase.create()
            try queue.write { db in
                let conversation = try insert(item, db)
                let want = Dictionary(uniqueKeysWithValues: item.want.map { ($0.key, $0.version) })
                for (key, all) in Dictionary(grouping: item.artifacts, by: \.key) {
                    let versions = try ChatArtifactQueries.versions(db, conversationID: conversation, key: key).map(\.version)
                    XCTAssertEqual(versions.last, want[key], "\(item.name): \(key)")
                    XCTAssertEqual(versions, versions.sorted(), "\(item.name): \(key)")
                    XCTAssertEqual(try ChatArtifactQueries.highestVersion(db, conversationID: conversation, key: key),
                                   all.map(\.version).max(), "\(item.name): \(key) counts every branch")
                }
                XCTAssertNil(try ChatArtifactQueries.highestVersion(db, conversationID: conversation, key: "no such key"))
            }
        }
    }

    /// The same trees as a list: each key once, by its current version, the newest first.
    func testCurrentListCases() throws {
        for item in try currentCases() {
            let queue = try TestDatabase.create()
            try queue.write { db in
                let conversation = try insert(item, db)
                let rows = try ChatArtifactQueries.currentList(db, conversationID: conversation)
                XCTAssertEqual(rows.map { "\($0.key) v\($0.version)" }, item.want.map { "\($0.key) v\($0.version)" }, item.name)
                XCTAssertEqual(rows.map(\.createdAt), rows.map(\.createdAt).sorted(by: >), item.name)
                for row in rows {
                    let current = try XCTUnwrap(try ChatArtifactQueries.versions(db, conversationID: conversation, key: row.key).last)
                    XCTAssertEqual([row.id, row.edited ? 1 : 0], [current.id, current.edited ? 1 : 0], item.name)
                }
            }
        }
    }

    /// What the row tells: the answer it changed in, the owner's edit, a table's rows without its header.
    func testCurrentListFacts() throws {
        func list() throws -> [ChatArtifactRow] {
            try dbQueue.read { try ChatArtifactQueries.currentList($0, conversationID: conversationID) }
        }
        XCTAssertEqual(try list(), [])
        let m1 = try insertAssistantMessage()
        _ = try save(doc("a"), message: m1)
        for (key, csv) in [("two", "a,b\n1,\"x\ny\"\n3,4\n"), ("none", "a,b"), ("blank", "")] {
            _ = try save(ArtifactDraft(key: key, kind: "table", title: "", meta: [:], content: csv, isComplete: true), message: m1)
        }
        let m2 = try insertAssistantMessage()
        _ = try save(doc("b"), message: m2)
        let rows = Dictionary(uniqueKeysWithValues: try list().map { ($0.key, $0) })
        XCTAssertEqual(rows["q3"]?.inLastAnswer, true)
        XCTAssertNil(try XCTUnwrap(rows["q3"]).rowCount)
        XCTAssertEqual(rows["two"]?.inLastAnswer, false)
        XCTAssertEqual(["two", "none", "blank"].map { rows[$0]?.rowCount }, [2, 0, 0])
        XCTAssertEqual(rows["two"]?.title, "two", "an artifact without a title goes by its key")
        _ = try save(doc("c"), message: m2, edited: true)
        XCTAssertEqual(try list().first?.edited, true)
        // Another chat's newest answer is not this one's.
        let m3 = try dbQueue.write { db in
            try TestDatabase.insertChatMessage(db, conversationID: try TestDatabase.insertChatConversation(db), role: "assistant", text: "")
        }
        XCTAssertGreaterThan(m3, m2)
        XCTAssertEqual(try list().first?.inLastAnswer, true)
    }

    /// A leaf whose message is gone, or is another chat's, is none: the feed and the versions show every message then.
    func testALeafThatIsNotThereIsNone() throws {
        let message = try insertAssistantMessage()
        let foreign = try dbQueue.write { db in
            try TestDatabase.insertChatMessage(db, conversationID: try TestDatabase.insertChatConversation(db), role: "assistant", text: "")
        }
        for (stored, leaf) in [(message, message), (foreign, nil), (foreign + 1, nil), (nil, nil)] as [(Int64?, Int64?)] {
            try dbQueue.write { db in
                try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [stored, conversationID])
                XCTAssertEqual(try ChatArtifactQueries.activeLeaf(db, conversationID: conversationID), leaf)
            }
        }
    }

    // MARK: - Kept artifacts (chat knowledge)

    private func kept(_ key: String = "q3") throws -> Int? {
        try dbQueue.read { try ChatArtifactQueries.keptVersion($0, conversationID: conversationID, artifactKey: key) }
    }

    func testKeepPinsAVersionAndUnkeepRemovesIt() throws {
        XCTAssertNil(try kept())
        try dbQueue.write { try ChatArtifactQueries.keep($0, conversationID: conversationID, artifactKey: "q3", version: 1) }
        XCTAssertEqual(try kept(), 1)
        XCTAssertNil(try kept("other"))

        // Update in Knowledge: the newer version replaces the kept one.
        try dbQueue.write { try ChatArtifactQueries.keep($0, conversationID: conversationID, artifactKey: "q3", version: 3) }
        XCTAssertEqual(try kept(), 3)
        let rows = try dbQueue.read {
            try Row.fetchAll($0, sql: "SELECT kept_at FROM chat_knowledge_artifacts")
        }
        XCTAssertEqual(rows.count, 1)
        XCTAssertFalse((rows.first?["kept_at"] as String?)?.isEmpty ?? true)

        try dbQueue.write { try ChatArtifactQueries.unkeep($0, conversationID: conversationID, artifactKey: "q3") }
        XCTAssertNil(try kept())
        // Removing what is not kept is a clean no-op.
        try dbQueue.write { try ChatArtifactQueries.unkeep($0, conversationID: conversationID, artifactKey: "q3") }
    }
}
