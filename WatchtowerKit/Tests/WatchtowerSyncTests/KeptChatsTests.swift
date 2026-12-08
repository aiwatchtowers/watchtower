import Foundation
import GRDB
import os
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

    private func chat(_ id: String, text: String? = nil, at modified: Date? = nil) -> CloudRecord {
        CloudRecord(
            recordName: SliceKind.sessionChat.recordName(id: id), zone: .data, kind: SliceKind.sessionChat.rawValue,
            modifiedAt: modified ?? start, payload: Data("{\"session_id\":\"\(id)\",\"text\":\"\(text ?? marker)\"}".utf8))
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

    private func read(_ store: ReplicaStore, _ id: String) throws -> ReplicaStore.KeptChatRead {
        try store.reader.read { db in try store.keptChat(recordName: SliceKind.sessionChat.recordName(id: id), from: db) }
    }

    /// The opened kept chat, or nil for none or unopenable.
    private func kept(_ store: ReplicaStore, _ id: String) throws -> KeptChat? {
        if case .kept(let chat) = try read(store, id) { return chat }
        return nil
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
        try store.apply(batch([try await transport.seal(chat("s1", text: "second", at: start.addingTimeInterval(60)))], token: 2))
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
            try await keep(store, [chat("s\(index)", at: now.value)], token: index + 1)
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

    func testAKeptRowThatDoesNotOpenReadsUnopenableAndDropGoesWithIt() async throws {
        let store = try makeStore()
        try await keep(store, [chat("s1")], token: 1)
        let name = SliceKind.sessionChat.recordName(id: "s1")
        try corrupt(store, name)
        XCTAssertEqual(try read(store, "s1"), .unopenable(epoch: 1, seq: 1))
        XCTAssertEqual(try keptCount(store), 1, "a read never deletes")

        try store.dropKeptChat(recordName: name, epoch: 1, seq: 1)
        XCTAssertEqual(try keptCount(store), 0)
        XCTAssertEqual(try read(store, "s1"), .none)
    }

    func testGoneEpochKeysReadUnopenableNotAThrow() async throws {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys)) { [now] in now.value }
        try await keep(store, [chat("s1")], token: 1)
        _ = try keys.updateHubLink(TestE2E.hubID.uuidString) { link in
            var changed = link
            changed.epochs = []
            return changed
        }
        XCTAssertEqual(try read(store, "s1"), .unopenable(epoch: 1, seq: 1))
        try store.dropKeptChat(recordName: SliceKind.sessionChat.recordName(id: "s1"), epoch: 1, seq: 1)
        XCTAssertEqual(try keptCount(store), 0)
    }

    func testDropWithAStaleStampLeavesTheNewerRow() async throws {
        let store = try makeStore()
        try await keep(store, [chat("s1")], token: 1)
        let name = SliceKind.sessionChat.recordName(id: "s1")
        try store.dropKeptChat(recordName: name, epoch: 1, seq: 99)
        try store.dropKeptChat(recordName: name, epoch: 0, seq: 1)
        XCTAssertEqual(try keptCount(store), 1)
    }

    func testALockedKeychainThrowsInsteadOfReadingNone() async throws {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys)) { [now] in now.value }
        try await keep(store, [chat("s1")], token: 1)
        keys.isLocked = true
        XCTAssertThrowsError(try read(store, "s1")) { XCTAssertEqual($0 as? KeyStoreError, .locked) }
        XCTAssertEqual(try keptCount(store), 1)
    }

    func testAnExpiredRowIsNotServedWithoutAnyWrite() async throws {
        let store = try makeStore()
        try await keep(store, [chat("s1")], token: 1)
        now.value = start.addingTimeInterval(KeptChats.maxAge + 1)
        XCTAssertEqual(try read(store, "s1"), .none)
    }

    func testTheStampReadsWithoutOpeningAndFollowsTheAgeLimit() async throws {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys)) { [now] in now.value }
        let name = SliceKind.sessionChat.recordName(id: "s1")
        func stamp() throws -> KeptChatStamp? { try store.reader.read { try store.keptChatStamp(recordName: name, from: $0) } }
        XCTAssertNil(try stamp(), "none kept")
        // One hub, so the second record's seq is above the first's.
        let hub = TestE2E.hubTransport(TestE2E.hub())
        try store.apply(batch([try await hub.seal(chat("s1"))], token: 1))
        try store.indexPending()
        let first = try XCTUnwrap(try stamp())
        try store.apply(batch([try await hub.seal(chat("s1", text: "newer"))], token: 2))
        try store.indexPending()
        guard case .kept(let kept) = try read(store, "s1") else { return XCTFail("not kept") }
        XCTAssertGreaterThan(kept.seq, first.seq, "the newer record replaced the kept one")
        XCTAssertEqual(try stamp(), KeptChatStamp(epoch: kept.epoch, seq: kept.seq), "the stamp follows it")
        // A locked keychain would make an open throw: the stamp needs no key.
        keys.isLocked = true
        XCTAssertEqual(try stamp(), KeptChatStamp(epoch: kept.epoch, seq: kept.seq))
        now.value = start.addingTimeInterval(KeptChats.maxAge + 1)
        XCTAssertNil(try stamp(), "past the age limit, as the open read")
    }

    func testKeptAtIsTheHubsWriteTimeNotTheIndexTime() async throws {
        let store = try makeStore()
        let older = chat("old", at: start.addingTimeInterval(-100))
        let newer = chat("new", at: start.addingTimeInterval(-10))
        let future = chat("future", at: start.addingTimeInterval(500))
        try await keep(store, [older, newer, future], token: 1)
        XCTAssertEqual(try kept(store, "old")?.keptAt, start.addingTimeInterval(-100))
        XCTAssertEqual(try kept(store, "new")?.keptAt, start.addingTimeInterval(-10))
        XCTAssertEqual(try kept(store, "future")?.keptAt, start, "capped at the clock")
    }

    func testPruneOrderFollowsTheHubsWriteTime() async throws {
        let store = try makeStore()
        var records: [CloudRecord] = []
        for index in 0..<(KeptChats.maxRows + 2) {
            records.append(chat("s\(index)", at: start.addingTimeInterval(Double(-index))))
        }
        try await keep(store, records, token: 1)
        XCTAssertEqual(try keptCount(store), KeptChats.maxRows)
        XCTAssertNotNil(try kept(store, "s0"))
        XCTAssertNil(try kept(store, "s\(KeptChats.maxRows)"), "the oldest by write time goes")
        XCTAssertNil(try kept(store, "s\(KeptChats.maxRows + 1)"))
    }

    func testAChatDeletedBeforeItWasIndexedIsStillKept() async throws {
        let keys = try TestE2E.phoneStore()
        keys.isLocked = true
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys)) { [now] in now.value }
        let sealed = try await seal([chat("s1"), chat("gone", text: "other")])
        try store.apply(batch(sealed, token: 1))
        XCTAssertTrue(try store.indexPending().isEmpty, "locked: nothing opens")
        try store.apply(batch([], deleted: sealed.map(\.recordName), token: 2))
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM slice_records") as Int?, 0)

        keys.isLocked = false
        try store.indexPending()
        XCTAssertNotNil(try kept(store, "s1"))
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
    }

    func testADeletedUnindexedRecordOfAnotherKindIsDiscarded() async throws {
        let keys = try TestE2E.phoneStore()
        keys.isLocked = true
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys)) { [now] in now.value }
        let ask = CloudRecord(
            recordName: SliceKind.ownerAsk.recordName(id: "42"), zone: .data, kind: SliceKind.ownerAsk.rawValue,
            modifiedAt: start, payload: Data("{\"id\":42}".utf8))
        let sealed = try await seal([ask])
        try store.apply(batch(sealed, token: 1))
        try store.apply(batch([], deleted: sealed.map(\.recordName), token: 2))
        keys.isLocked = false
        try store.indexPending()
        XCTAssertEqual(try keptCount(store), 0)
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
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

    // MARK: - Fix round 2

    private func stashCandidate(_ store: ReplicaStore, _ record: CloudRecord) throws {
        try store.writer.write { db in
            try db.execute(
                sql: "INSERT INTO kept_candidates (wire_name, epoch, seq, envelope, modified_at) VALUES (?, 1, 1, ?, ?)",
                arguments: [record.recordName, record.payload, start.timeIntervalSince1970])
        }
    }

    private func lockedStore() throws -> (ReplicaStore, InMemoryPhoneKeyStore) {
        let keys = try TestE2E.phoneStore()
        keys.isLocked = true
        let clock = now
        return (try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys)) { clock.value }, keys)
    }

    func testANewerStashBetweenReadAndWriteSurvivesAndIsKeptNextPass() async throws {
        let (store, keys) = try lockedStore()
        let transport = TestE2E.hubTransport(TestE2E.hub())
        let first = try await transport.seal(chat("s1", text: "five"))
        try store.apply(batch([first], token: 1))
        try store.apply(batch([], deleted: [first.recordName], token: 2))
        keys.isLocked = false
        let second = try await transport.seal(chat("s1", text: "six"))
        try store.indexPending {
            // A concurrent apply + delete stashes a newer envelope under the same wire name.
            XCTAssertNoThrow(try store.apply(batch([second], token: 3)))
            XCTAssertNoThrow(try store.apply(batch([], deleted: [second.recordName], token: 4)))
        }
        XCTAssertNil(try kept(store, "s1"), "the replaced candidate is neither kept nor deleted")
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 1)

        try store.indexPending()
        let chat = try XCTUnwrap(try kept(store, "s1"))
        XCTAssertEqual(chat.seq, 2)
        XCTAssertEqual(String(bytes: chat.payload, encoding: .utf8)?.contains("six"), true)
    }

    func testAnOlderCandidateNeverOverwritesANewerKeptRow() async throws {
        let (store, keys) = try lockedStore()
        let transport = TestE2E.hubTransport(TestE2E.hub())
        let older = try await transport.seal(chat("s1", text: "older"))
        let newer = try await transport.seal(chat("s1", text: "newer"))
        try store.apply(batch([older], token: 1))
        try store.apply(batch([], deleted: [older.recordName], token: 2))
        // The newer record is applied under a store that can index it at once, then the phone locks again.
        keys.isLocked = false
        try store.indexPending() // promotes the older candidate first
        XCTAssertEqual(try kept(store, "s1")?.seq, 1)
        try store.apply(batch([newer], token: 3))
        try store.indexPending()
        XCTAssertEqual(try kept(store, "s1")?.seq, 2)
        // Now an older stash arrives for promotion.
        try stashCandidate(store, older)
        try store.indexPending()
        XCTAssertEqual(try kept(store, "s1")?.seq, 2, "the older copy does not replace the newer one")
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
    }

    func testANewerLiveRowBeatsASameNameCandidateInOnePass() async throws {
        let (store, keys) = try lockedStore()
        let transport = TestE2E.hubTransport(TestE2E.hub())
        let older = try await transport.seal(chat("s1", text: "older"))
        let newer = try await transport.seal(chat("s1", text: "newer"))
        try store.apply(batch([older], token: 1))
        try store.apply(batch([], deleted: [older.recordName], token: 2))
        try store.apply(batch([newer], token: 3))
        keys.isLocked = false
        try store.indexPending()
        let chat = try XCTUnwrap(try kept(store, "s1"))
        XCTAssertEqual(chat.seq, 2)
        XCTAssertEqual(String(bytes: chat.payload, encoding: .utf8)?.contains("newer"), true)
    }

    func testARouteChangeSweepStashesAnUnindexedChat() async throws {
        let (store, keys) = try lockedStore()
        XCTAssertFalse(try store.adoptRoute("cloudkit"))
        try store.apply(batch(try await seal([chat("s1")]), token: 1))
        XCTAssertTrue(try store.adoptRoute("relay"))
        let other = CloudRecord(
            recordName: SliceKind.ownerAsk.recordName(id: "42"), zone: .data, kind: SliceKind.ownerAsk.rawValue,
            modifiedAt: start, payload: Data("{\"id\":42}".utf8))
        try store.apply(batch(try await seal([other]), token: 1))
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM slice_records WHERE plain_name IS NULL AND needs_index = 1") as Int?, 1,
                       "only the new transport's record remains")
        keys.isLocked = false
        try store.indexPending()
        XCTAssertNotNil(try kept(store, "s1"))
    }

    func testTheCandidateStashIsCappedAndOldestGoFirst() async throws {
        let (store, _) = try lockedStore()
        let total = KeptChats.maxCandidates + 5
        var records: [CloudRecord] = []
        for index in 0..<total { records.append(chat("c\(index)", at: start.addingTimeInterval(Double(-index)))) }
        let sealed = try await seal(records)
        try store.apply(batch(sealed, token: 1))
        try store.apply(batch([], deleted: sealed.map(\.recordName), token: 2))
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, KeptChats.maxCandidates)
        XCTAssertEqual(
            try scalar(store, "SELECT MIN(modified_at) FROM kept_candidates") as Double?,
            start.timeIntervalSince1970 - Double(KeptChats.maxCandidates - 1))
    }

    func testAFutureDatedStashIsCappedAtTheClockAndPrunedOnTime() async throws {
        let (store, _) = try lockedStore()
        let sealed = try await seal([chat("s1", at: start.addingTimeInterval(30 * 24 * 60 * 60))])
        try store.apply(batch(sealed, token: 1))
        try store.apply(batch([], deleted: sealed.map(\.recordName), token: 2))
        XCTAssertEqual(try scalar(store, "SELECT modified_at FROM kept_candidates") as Double?, start.timeIntervalSince1970)

        now.value = start.addingTimeInterval(KeptChats.maxAge + 1)
        try store.apply(batch([], token: 3))
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
    }

    // MARK: - Final review fix wave

    /// FEED-06 guard: a frozen hub (the Mac removed this phone) keeps no chat, kept or waiting.
    func testDropAllKeptChatsEmptiesBothTables() async throws {
        let (store, keys) = try lockedStore()
        keys.isLocked = false
        try await keep(store, [chat("s1"), chat("s2")], token: 1)
        keys.isLocked = true
        let sealed = try await seal([chat("s3")])
        try store.apply(batch(sealed, token: 2))
        try store.apply(batch([], deleted: sealed.map(\.recordName), token: 3))
        XCTAssertEqual(try keptCount(store), 2)
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 1)

        try store.dropAllKeptChats()
        XCTAssertEqual(try keptCount(store), 0)
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
        keys.isLocked = false
        try store.indexPending()
        XCTAssertEqual(try keptCount(store), 0, "nothing comes back")
    }

    /// An index pass with nothing to open (an offline phone) still drops expired copies and candidates.
    func testAnIndexPassWithNothingToOpenStillPrunes() async throws {
        let (store, keys) = try lockedStore()
        keys.isLocked = false
        try await keep(store, [chat("old")], token: 1)
        keys.isLocked = true
        let sealed = try await seal([chat("waiting")])
        try store.apply(batch(sealed, token: 2))
        try store.apply(batch([], deleted: sealed.map(\.recordName), token: 3))

        now.value = start.addingTimeInterval(KeptChats.maxAge - 1)
        XCTAssertTrue(try store.indexPending().isEmpty)
        XCTAssertEqual(try keptCount(store), 1, "inside the limit")

        now.value = start.addingTimeInterval(KeptChats.maxAge + 1)
        XCTAssertTrue(try store.indexPending().isEmpty, "locked: nothing opens")
        XCTAssertEqual(try keptCount(store), 0)
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
    }

    /// A replica format change drops the kept chats with the slice rows they copy.
    func testAFormatChangeDropsTheKeptTables() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("kept-format-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("replica.sqlite").path
        let clock = now
        do {
            let store = try ReplicaStore(path: path, opener: TestE2E.opener()) { clock.value }
            try await keep(store, [chat("s1")], token: 1)
            try await store.writer.write { db in
                try db.execute(
                    sql: "INSERT INTO kept_candidates (wire_name, epoch, seq, envelope, modified_at) VALUES ('w', 1, 1, X'00', 0)")
            }
            XCTAssertEqual(try keptCount(store), 1)
        }
        try await DatabaseQueue(path: path).write { db in
            try db.execute(sql: "UPDATE replica_meta SET value = '1' WHERE key = 'replica_format'")
        }
        let reopened = try ReplicaStore(path: path, opener: TestE2E.opener()) { clock.value }
        XCTAssertEqual(try keptCount(reopened), 0)
        XCTAssertEqual(try scalar(reopened, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
    }

    /// A new, unindexed version of a record of another kind is deleted, not stashed: it cannot push a chat out.
    func testAnUnindexedVersionOfAnotherKindIsNotStashed() async throws {
        let (store, keys) = try lockedStore()
        let transport = TestE2E.hubTransport(TestE2E.hub())
        let ask = CloudRecord(
            recordName: SliceKind.ownerAsk.recordName(id: "42"), zone: .data, kind: SliceKind.ownerAsk.rawValue,
            modifiedAt: start, payload: Data("{\"id\":42}".utf8))
        let first = try await transport.seal(ask)
        keys.isLocked = false
        try store.apply(batch([first], token: 1))
        try store.indexPending()
        keys.isLocked = true
        let second = try await transport.seal(ask)
        try store.apply(batch([second], token: 2))
        XCTAssertEqual(
            try scalar(store, "SELECT COUNT(*) FROM slice_records WHERE needs_index = 1 AND kind IS NOT NULL") as Int?, 1,
            "a known kind waits for its index pass")
        try store.apply(batch([], deleted: [second.recordName], token: 3))
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
    }

    /// `seq` is a u64: a copy past Int64.max is newer than one below it, as `data_seen` orders them.
    func testASeqPastInt64MaxReplacesTheKeptRow() async throws {
        let store = try makeStore()
        let below = TestE2E.hubTransport(TestE2E.hub(firstSeq: UInt64(Int64.max)))
        try store.apply(batch([try await below.seal(chat("s1", text: "below"))], token: 1))
        try store.indexPending()
        XCTAssertEqual(try kept(store, "s1")?.seq, Int64.max)

        let above = TestE2E.hubTransport(TestE2E.hub(firstSeq: UInt64(Int64.max) + 1))
        try store.apply(batch([try await above.seal(chat("s1", text: "above"))], token: 2))
        try store.indexPending()
        let newest = try XCTUnwrap(try kept(store, "s1"))
        XCTAssertEqual(UInt64(bitPattern: newest.seq), UInt64(Int64.max) + 1)
        XCTAssertEqual(String(bytes: newest.payload, encoding: .utf8)?.contains("above"), true)

        // And an older copy below Int64.max does not replace it.
        try stashCandidate(store, try await TestE2E.hubTransport(TestE2E.hub()).seal(chat("s1", text: "older")))
        try store.indexPending()
        XCTAssertEqual(UInt64(bitPattern: try XCTUnwrap(try kept(store, "s1")).seq), UInt64(Int64.max) + 1)
    }

    // MARK: - Follow-up

    /// After `dropAllKeptChats` the store keeps no chat, whoever writes next (a fetch in flight at the freeze): a
    /// chat deleted unindexed is not stashed, a pending chat is indexed but not kept.
    func testAfterTheDropTheStoreKeepsNoChat() async throws {
        let (store, keys) = try lockedStore()
        let sealed = try await seal([chat("s1"), chat("gone", text: "other")])
        try store.apply(batch([sealed[0]], token: 1))
        try store.dropAllKeptChats()
        try store.apply(batch([sealed[1]], token: 2))
        try store.apply(batch([], deleted: [sealed[1].recordName], token: 3))
        keys.isLocked = false

        let indexed = try store.indexPending()
        XCTAssertEqual(indexed.map(\.recordName), [SliceKind.sessionChat.recordName(id: "s1")], "the row is still indexed")
        XCTAssertEqual(try keptCount(store), 0)
        XCTAssertEqual(try scalar(store, "SELECT COUNT(*) FROM kept_candidates") as Int?, 0)
    }

    /// A reader holding a snapshot keeps the TRUNCATE checkpoint busy: the rows still go, nothing throws, the call
    /// says the WAL was not truncated, and a deferred try (through `keptCheckpointSleep`) truncates it once the
    /// reader is gone.
    func testABusyCheckpointStillDropsTheRowsAndTruncatesLater() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("kept-busy-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("replica.sqlite").path
        let clock = now
        let gate = AsyncStream.makeStream(of: Void.self)
        let sleeps = OSAllocatedUnfairLock(initialState: [Duration]())
        let sleep: @Sendable (Duration) async -> Void = { duration in
            sleeps.withLock { $0.append(duration) }
            var gates = gate.stream.makeAsyncIterator()
            _ = await gates.next()
        }
        let store = try ReplicaStore(
            path: path, opener: TestE2E.opener(), keptChatsClock: { clock.value }, keptCheckpointSleep: sleep)
        try await keep(store, [chat("s1")], token: 1)

        // Another connection reads inside a transaction on its own thread and holds it until released.
        let reader = try DatabaseQueue(path: path)
        let reading = DispatchSemaphore(value: 0)
        let release = DispatchSemaphore(value: 0)
        let finished = DispatchSemaphore(value: 0)
        let readerError = OSAllocatedUnfairLock<(any Error)?>(initialState: nil)
        DispatchQueue.global().async {
            defer { finished.signal() }
            do {
                try reader.read { db in
                    defer { release.wait() }
                    _ = try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM kept_chats")
                    reading.signal()
                }
            } catch {
                readerError.withLock { $0 = error }
                reading.signal()
            }
        }
        XCTAssertEqual(reading.wait(timeout: .now() + 30), .success, "the reader never started")
        let truncated: Bool
        do {
            defer { release.signal() }
            XCTAssertNil(readerError.withLock { $0 })
            truncated = try store.dropAllKeptChats()
        }
        XCTAssertEqual(finished.wait(timeout: .now() + 30), .success, "the reader never ended")
        XCTAssertNil(readerError.withLock { $0 })
        XCTAssertFalse(truncated, "a reader held the WAL")
        XCTAssertEqual(try keptCount(store), 0, "the rows go anyway")
        try reader.close()

        let task = try XCTUnwrap(store.deferredWALTruncation.withLock { $0 }, "no deferred truncation")
        gate.continuation.yield()
        let later = await task.value
        XCTAssertTrue(later, "the deferred try truncated the WAL")
        XCTAssertEqual(sleeps.withLock { $0 }, [.seconds(1)])
        let walSize = (try? FileManager.default.attributesOfItem(atPath: path + "-wal")[.size] as? Int) ?? 0
        XCTAssertEqual(walSize, 0, "the WAL is empty")
    }
}
