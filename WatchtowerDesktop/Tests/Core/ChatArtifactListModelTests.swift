import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The list of the chat on screen: the latest read wins, and a read that failed is told, never shown as "no artifacts".
@MainActor
final class ChatArtifactListModelTests: XCTestCase {
    private struct Refusal: LocalizedError { var errorDescription: String? { "disk I/O error" } }

    /// Reads that end when the test says so, by their number.
    private actor Reads {
        private var waiting: [Int: CheckedContinuation<[ChatArtifactRow], any Error>] = [:]
        private var ended: [Int: Result<[ChatArtifactRow], any Error>] = [:]

        func read(_ number: Int) async throws -> [ChatArtifactRow] {
            if let result = ended[number] { return try result.get() }
            return try await withCheckedThrowingContinuation { waiting[number] = $0 }
        }

        func end(_ number: Int, _ result: Result<[ChatArtifactRow], any Error>) {
            if let read = waiting.removeValue(forKey: number) { read.resume(with: result) } else { ended[number] = result }
        }
    }

    private func row(_ key: String) -> ChatArtifactRow {
        ChatArtifactRow(id: 1, key: key, kind: "document", title: key, version: 1, createdAt: .distantPast, edited: false,
                        inLastAnswer: false, rowCount: nil)
    }

    /// Numbers the reads in the order the model starts them.
    private func make(_ reads: Reads) -> ChatArtifactListModel {
        var count = 0
        return ChatArtifactListModel { _ in
            count += 1
            return try await reads.read(count)
        }
    }

    func testReadsTheChat() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let chat = try await pool.write { db in
            let chat = try TestDatabase.insertChatConversation(db)
            let message = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "")
            _ = try ChatArtifactQueries.persistArtifacts(db, conversationID: chat, messageID: message,
                                                         text: ":::artifact key=\"t\" kind=\"table\" title=\"T\"\na\n1\n:::")
            return chat
        }
        let model = ChatArtifactListModel(db: pool)
        XCTAssertNil(model.rows, "not read yet")
        await model.load(conversationID: chat)?.value
        XCTAssertEqual(model.rows?.map(\.key), ["t"])
        XCTAssertEqual(model.rows?.first?.rowCount, 1)
        XCTAssertEqual(model.count, 1)
        XCTAssertNil(model.load(conversationID: nil), "the landing has none")
        XCTAssertNil(model.rows)
    }

    func testTheLatestReadWins() async {
        let reads = Reads()
        let model = make(reads)
        let early = model.load(conversationID: 1)
        let last = model.load(conversationID: 1)
        await reads.end(2, .success([row("new")]))
        await last?.value
        await reads.end(1, .success([row("old")]))
        await early?.value
        XCTAssertEqual(model.rows?.map(\.key), ["new"])
    }

    /// Another chat meanwhile: the old one's rows are not shown there, also when their read ends last.
    func testAnotherChatTakesNothingFromTheOldOne() async {
        let reads = Reads()
        let (old, fresh) = ([row("old")], [row("fresh")])
        let model = make(reads)
        let first = model.load(conversationID: 1)
        let second = model.load(conversationID: 2)
        await reads.end(2, .success(fresh))
        await second?.value
        XCTAssertEqual(model.rows, fresh)
        await reads.end(1, .success(old))
        await first?.value
        XCTAssertEqual(model.rows, fresh)
        let third = model.load(conversationID: 1)
        XCTAssertNil(model.rows, "not read yet in this chat")
        await reads.end(3, .success(old))
        await third?.value
        XCTAssertEqual(model.rows, old)
    }

    func testAFailedReadIsToldAndKeepsTheRows() async {
        let reads = Reads()
        let model = make(reads)
        await reads.end(1, .failure(Refusal()))
        await model.load(conversationID: 1)?.value
        XCTAssertNil(model.rows, "not an empty list")
        XCTAssertEqual(model.failure, "Could not read the artifacts: disk I/O error")
        await reads.end(2, .success([row("a")]))
        await model.load(conversationID: 1)?.value
        XCTAssertNil(model.failure)
        await reads.end(3, .failure(Refusal()))
        await model.load(conversationID: 1)?.value
        XCTAssertEqual(model.rows?.map(\.key), ["a"])
        XCTAssertNotNil(model.failure)
        _ = model.load(conversationID: 2)
        XCTAssertNil(model.failure, "the old chat's")
        await reads.end(4, .success([]))
    }
}
