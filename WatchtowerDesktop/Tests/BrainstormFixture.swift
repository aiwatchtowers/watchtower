import Foundation
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// One target and its chats over a test database, for the brainstorm tests
/// (quiet start, part 3).
@MainActor
final class BrainstormFixture {
    static let intent = "Show the new report."

    let manager: DatabaseManager
    let tower: FakeChatTower
    let targets: TargetsViewModel
    let target: Target
    private let path: String

    init(intent: String = BrainstormFixture.intent) throws {
        (manager, path) = try TestDatabase.createDatabaseManager()
        tower = FakeChatTower(db: manager.dbPool)
        targets = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: "Prepare the client demo", intent: intent,
                                     periodStart: "2026-08-01", periodEnd: "2026-08-31")
        }
        target = try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
    }

    func cleanUp() { TestDatabase.cleanup(path: path) }

    // MARK: - Chats

    /// A chat of the target whose stored mark is `mark`.
    func conversation(_ mark: BrainstormState = .open) throws -> Int64 {
        try manager.dbPool.write { db in
            let id = try ChatConversationQueries.create(
                db, title: "Brainstorm", contextType: "target", contextID: String(target.id)).id
            try db.execute(sql: "UPDATE chat_conversations SET brainstorm = ? WHERE id = ?", arguments: [mark.rawValue, id])
            return id
        }
    }

    func chat(_ conversationID: Int64, _ service: any AIServiceProtocol, cliRunner: CLIRunnerProtocol? = nil) -> TargetChatViewModel {
        TargetChatViewModel(target: target, viewModel: targets, dbManager: manager, writes: ChatWrites(tower: tower),
                            conversationID: conversationID, aiService: service, cliRunner: cliRunner, toolsAvailable: true)
    }

    /// A chat with the mark `mark` that answered one owner message with `replies[0]`.
    func answered(_ mark: BrainstormState = .open, _ replies: [String]) async throws -> TargetChatViewModel {
        let chat = chat(try conversation(mark), Self.service(replies))
        await ask(chat)
        return chat
    }

    static func service(_ replies: [String]) -> MockClaudeService {
        MockClaudeService(eventSequence: replies.map { [.sessionID("s1"), .text($0), .done] })
    }

    func ask(_ chat: TargetChatViewModel, _ text: String = "Enough, write it down") async {
        chat.inputText = text
        chat.send()
        await settle(chat)
    }

    /// Every turn under way, follow-ups included, has ended.
    func settle(_ chat: TargetChatViewModel) async {
        await chat.engine.finished()
        await untilObserved { !chat.isStreaming }
        await chat.engine.finished()
    }

    // MARK: - Replies

    /// An action block as the model writes it; back ticks in a value are
    /// escaped, since a bare fence would end the block.
    static func block(_ type: String, _ fields: [String: Any] = [:], execute: Bool = false) throws -> String {
        var object = fields
        object["type"] = type
        object["reason"] = "the answers name it"
        if execute { object["mode"] = "execute" }
        let data = try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])
        let json = String(bytes: data, encoding: .utf8)?.replacingOccurrences(of: "`", with: "\\u0060") ?? ""
        return "```watchtower-action\n\(json)\n```"
    }

    static let question = """
        ```watchtower-question
        {"questions": [{"id": "q", "question": "Which report?", "multi": false,
          "options": [{"label": "New", "description": "The new one"}, {"label": "Old", "description": "The old one"}]}]}
        ```
        """

    // MARK: - Stored rows (synchronous: GRDB's async overload would win in an autoclosure)

    func stored(_ id: Int? = nil) throws -> Target {
        let id = id ?? target.id
        return try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
    }

    func mark(_ conversationID: Int64) throws -> String? {
        try manager.dbPool.read { db in
            try String.fetchOne(db, sql: "SELECT brainstorm FROM chat_conversations WHERE id = ?", arguments: [conversationID])
        }
    }

    func messages(_ conversationID: Int64, role: String) throws -> [String] {
        try manager.dbPool.read { db in
            try ChatMessageQueries.fetchByConversation(db, conversationID: conversationID).filter { $0.role == role }.map(\.text)
        }
    }

    func conversations() throws -> [ChatConversation] {
        try manager.dbPool.read { db in
            try ChatConversationQueries.fetchAllByContext(db, type: "target", id: String(target.id))
        }
    }

    func editIntent(_ text: String, of id: Int? = nil) throws {
        let id = id ?? target.id
        try manager.dbPool.write { db in try TargetQueries.updateIntent(db, id: id, intent: text) }
    }

    func execute(_ sql: String) throws {
        try manager.dbPool.write { db in try db.execute(sql: sql) }
    }

    func child(_ text: String, intent: String) throws -> Int {
        try manager.dbPool.write { db in
            try TargetQueries.create(db, text: text, intent: intent, periodStart: "2026-08-01",
                                     periodEnd: "2026-08-31", parentId: target.id)
        }
    }
}
