import Foundation
import GRDB
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// `kept_chats` (board #2713, FEED-06): the phone keeps the last `session_chat` envelope it received, as
/// ciphertext, newest 20 and at most 7 days, and opens it with the store's opener. The clock is injected.
final class KeptChatsTests: XCTestCase {
    private let start = Date(timeIntervalSince1970: 1_700_000_000)
    private let marker = "Rollout notes for Acme"
    private var now = ClockBox()

    private final class ClockBox: @unchecked Sendable {
        private let lock = NSLock()
        private var date = Date(timeIntervalSince1970: 1_700_000_000)
        var value: Date {
            get { lock.withLock { date } }
            set { lock.withLock { date = newValue } }
        }
    }

    private func makeStore() throws -> ReplicaStore {
        let clock = now
        return try ReplicaStore.inMemory(opener: TestE2E.opener()) { clock.value }
    }

    private func chat(_ id: String, text: String? = nil) -> CloudRecord {
        CloudRecord(
            recordName: SliceKind.sessionChat.recordName(id: id), zone: .data, kind: SliceKind.sessionChat.rawValue,
            modifiedAt: start, payload: Data("{\"session_id\":\"\(id)\",\"text\":\"\(text ?? marker)\"}".utf8))
    }

    private func batch(_ records: [CloudRecord], deleted: [String] = [], token: Int) -> CloudChangeBatch {
        CloudChangeBatch(changed: records, deletedRecordNames: deleted, newToken: CloudChangeToken(value: token))
    }

    private func seal(_ records: [CloudRecord]) async throws -> [CloudRecord] {
        let transport = TestE2E.hubTransport(TestE2E.hub())
        var sealed: [CloudRecord] = []
        for record in records { sealed.append(try await transport.seal(record)) }
        return sealed
    }

    private func keep(_ store: ReplicaStore, _ records: [CloudRecord], token: Int) async throws {
        try store.apply(batch(try await seal(records), token: token))
        try store.indexPending()
    }

    private func kept(_ store: ReplicaStore, _ id: String) throws -> KeptChat? {
        try store.reader.read { db in try store.keptChat(recordName: SliceKind.sessionChat.recordName(id: id), from: db) }
    }

    /// Synchronous: inside an async test GRDB would pick its async overloads.
    private func scalar<T: DatabaseValueConvertible & StatementColumnConvertible>(_ store: ReplicaStore, _ sql: String) throws -> T? {
        try store.reader.read { db in try T.fetchOne(db, sql: sql) }
    }

    private func keptCount(_ store: ReplicaStore) throws -> Int {
        try scalar(store, "SELECT COUNT(*) FROM kept_chats") ?? 0
    }

    private func corrupt(_ store: ReplicaStore, _ name: String) throws {
        try store.writer.write { db in
            try db.execute(
                sql: "UPDATE kept_chats SET envelope = X'00' || substr(envelope, 2) WHERE record_name = ?", arguments: [name])
        }
    }

    func testApplyKeepsTheEnvelopeAndItOpens() async throws {
        let store = try makeStore()
        try await keep(store, [chat("s1")], token: 1)

        let chat = try XCTUnwrap(try kept(store, "s1"))
        XCTAssertEqual(String(bytes: chat.payload, encoding: .utf8)?.contains(marker), true)
        XCTAssertEqual(chat.keptAt, start)
        XCTAssertEqual(chat.seq, 1)
    }

    func testOtherKindsAreNotKept() async throws {
        let store = try makeStore()
        let ask = CloudRecord(
            recordName: SliceKind.ownerAsk.recordName(id: "42"), zone: .data, kind: SliceKind.ownerAsk.rawValue,
            modifiedAt: start, payload: Data("{\"id\":42}".utf8))
        try await keep(store, [ask], token: 1)
        XCTAssertEqual(try keptCount(store), 0)
    }

    func testTheKeptCopySurvivesTheRecordsDeletion() async throws {
        let store = try makeStore()
        let sealed = try await seal([chat("s1")])
        try store.apply(batch(sealed, token: 1))
        try store.indexPending()
        try store.apply(batch([], deleted: [sealed[0].recordName], token: 2))

        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM slice_records") as Int?, 0)
        XCTAssertNotNil(try kept(store, "s1"))
    }

    func testANewerRecordReplacesTheKeptOne() async throws {
        let store = try makeStore()
        try await keep(store, [chat("s1")], token: 1)
        now.value = start.addingTimeInterval(60)
        let transport = TestE2E.hubTransport(TestE2E.hub(firstSeq: 5))
        try store.apply(batch([try await transport.seal(chat("s1", text: "second"))], token: 2))
        try store.indexPending()

        let chat = try XCTUnwrap(try kept(store, "s1"))
        XCTAssertEqual(String(bytes: chat.payload, encoding: .utf8)?.contains("second"), true)
        XCTAssertEqual(chat.keptAt, start.addingTimeInterval(60))
        XCTAssertEqual(try keptCount(store), 1)
    }

    func testPrunesToTheNewestTwenty() async throws {
        let store = try makeStore()
        for index in 0..<(KeptChats.maxRows + 3) {
            now.value = start.addingTimeInterval(Double(index))
            try await keep(store, [chat("s\(index)")], token: index + 1)
        }
        XCTAssertEqual(try keptCount(store), KeptChats.maxRows)
        XCTAssertNil(try kept(store, "s0"))
        XCTAssertNil(try kept(store, "s2"))
        XCTAssertNotNil(try kept(store, "s3"))
        XCTAssertNotNil(try kept(store, "s\(KeptChats.maxRows + 2)"))
    }

    func testPrunesPastSevenDaysOnTheNextApply() async throws {
        let store = try makeStore()
        try await keep(store, [chat("old")], token: 1)
        now.value = start.addingTimeInterval(KeptChats.maxAge - 1)
        try store.apply(batch([], token: 2))
        XCTAssertNotNil(try kept(store, "old"), "inside the limit")

        now.value = start.addingTimeInterval(KeptChats.maxAge + 1)
        try store.apply(batch([], token: 3))
        XCTAssertNil(try kept(store, "old"))
        XCTAssertEqual(try keptCount(store), 0)
    }

    func testAKeptRowThatDoesNotOpenReadsNilAndDropGoesWithIt() async throws {
        let store = try makeStore()
        try await keep(store, [chat("s1")], token: 1)
        let name = SliceKind.sessionChat.recordName(id: "s1")
        try corrupt(store, name)
        XCTAssertNil(try kept(store, "s1"))
        XCTAssertEqual(try keptCount(store), 1, "a read never deletes")

        try store.dropKeptChat(recordName: name)
        XCTAssertEqual(try keptCount(store), 0)
    }

    func testALockedKeychainThrowsInsteadOfReadingNil() async throws {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys)) { [now] in now.value }
        try await keep(store, [chat("s1")], token: 1)
        keys.isLocked = true
        XCTAssertThrowsError(try kept(store, "s1"))
        XCTAssertEqual(try keptCount(store), 1)
    }

    func testTheKeptRowIsCiphertextAtRest() async throws {
        let store = try makeStore()
        let sealed = try await seal([chat("s1")])
        try store.apply(batch(sealed, token: 1))
        try store.indexPending()

        let envelope = try XCTUnwrap(scalar(store, "SELECT envelope FROM kept_chats") as Data?)
        XCTAssertEqual(envelope, sealed[0].payload)
        XCTAssertNil(envelope.range(of: Data(marker.utf8)))
    }
}
