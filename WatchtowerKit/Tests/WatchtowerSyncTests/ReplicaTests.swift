import GRDB
import os
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// End-to-end coverage for the mobile DataZone mirror: real RowPayloadCoder
/// payloads flow through InMemoryCloudTransport into ReplicaStore, and come
/// back out as decoded models via fetchAll.
final class ReplicaTests: XCTestCase {

    // MARK: - Fixtures

    /// A targets-shaped row: `ProbeRow` reads `id` and `text`; the other
    /// columns ride along to prove the coder carries every column.
    private func targetRow(id: Int, text: String, status: String = "todo", priority: String = "high") -> Row {
        Row([
            "id": id,
            "text": text,
            "intent": "build",
            "level": "week",
            "period_start": "2026-07-06",
            "period_end": "2026-07-12",
            "status": status,
            "priority": priority,
            "ownership": "mine",
            "progress": 0.4,
            "source_type": "manual",
            "created_at": "2026-07-06T10:00:00Z",
            "updated_at": "2026-07-06T11:00:00Z"
        ])
    }

    private func inboxRow(id: Int, snippet: String) -> Row {
        Row([
            "id": id,
            "channel_id": "C042",
            "message_ts": "1720000000.000100",
            "trigger_type": "dm",
            "snippet": snippet,
            "status": "pending",
            "priority": "high",
            "item_class": "actionable",
            "why_matters": "deploy is blocked on you"
        ])
    }

    /// Seqs of the records this test seals, in creation order: a later
    /// rewrite of a record is a newer version for the replica's guard.
    private var nextSeq: UInt64 = 1

    /// A data-zone record sealed by the test hub (the replica no longer
    /// accepts plaintext), under the hub's opaque wire name.
    private func dataRecord(
        kind: SliceKind,
        id: String,
        payload: Data,
        notifyLevel: String? = nil,
        modifiedAt: Date = Date(timeIntervalSince1970: 1_720_000_000)
    ) throws -> CloudRecord {
        defer { nextSeq += 1 }
        return try TestE2E.sealedDataRecord(
            CloudRecord(
                recordName: kind.recordName(id: id),
                zone: .data,
                kind: kind.rawValue,
                modifiedAt: modifiedAt,
                payload: payload,
                notifyLevel: notifyLevel
            ),
            seq: nextSeq
        )
    }

    /// The opaque wire name the hub files a plain record name under.
    private func wireName(_ plain: String) throws -> String {
        try TestE2E.hubTransport().wireName(plain: plain, zone: .data)
    }

    // MARK: - Hydrate + decode

    func testHydrateDecodesRowPayloads() async throws {
        let transport = InMemoryCloudTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "7",
                       payload: try RowPayloadCoder.payload(from: targetRow(id: 7, text: "Ship the replica", status: "in_progress"))),
            dataRecord(kind: .inboxItem, id: "3",
                       payload: try RowPayloadCoder.payload(from: inboxRow(id: 3, snippet: "can you check the deploy?")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)

        let result = try await hydrator.hydrateOnce()
        XCTAssertEqual(result.applied, 2)
        XCTAssertEqual(result.deleted, 0)

        let targets = try store.fetchAll(ProbeRow.self, kind: .target)
        XCTAssertEqual(targets, [ProbeRow(id: 7, text: "Ship the replica")])

        let items = try store.fetchAll(ProbeRow.self, kind: .inboxItem)
        XCTAssertEqual(items, [ProbeRow(id: 3, text: nil)])
        XCTAssertEqual(store.corruptCount(), 0)
    }

    // MARK: - Token advancement

    func testTokenAdvancesAndSecondHydrateAppliesNothing() async throws {
        let transport = InMemoryCloudTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "once")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        XCTAssertNil(try store.storedToken())

        let hydrator = ReplicaHydrator(transport: transport, store: store)
        _ = try await hydrator.hydrateOnce()
        XCTAssertEqual(try store.storedToken(), CloudChangeToken(value: 1))

        let second = try await hydrator.hydrateOnce()
        XCTAssertEqual(second.applied, 0)
        XCTAssertEqual(second.deleted, 0)

        // The token lives in the store, not the hydrator: a fresh hydrator
        // over the same store must not re-apply.
        let fresh = ReplicaHydrator(transport: transport, store: store)
        let replay = try await fresh.hydrateOnce()
        XCTAssertEqual(replay.applied, 0)
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).count, 1)
    }

    // MARK: - Deletion

    func testDeletionPropagatesToReplica() async throws {
        let transport = InMemoryCloudTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "doomed")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)
        _ = try await hydrator.hydrateOnce()
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).count, 1)

        try await transport.delete(recordNames: [wireName(SliceKind.target.recordName(id: "1"))], in: .data)
        let result = try await hydrator.hydrateOnce()
        XCTAssertEqual(result.deleted, 1)
        XCTAssertTrue(try store.fetchAll(ProbeRow.self, kind: .target).isEmpty)
    }

    // MARK: - Sort order

    /// Pins that `ReplicaSort` cases actually change fetch order — the old
    /// String sort-fragment param had zero order-variation coverage. Ids and
    /// modifiedAt are deliberately staggered so record_name order,
    /// newestFirst, and oldestFirst each produce a distinct sequence.
    func testFetchAllSortOrdersDiffer() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let base = Date(timeIntervalSince1970: 1_720_000_000)
        try store.apply(CloudChangeBatch(
            changed: [
                dataRecord(kind: .target, id: "1",
                           payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "newest")),
                           modifiedAt: base.addingTimeInterval(300)),
                dataRecord(kind: .target, id: "2",
                           payload: try RowPayloadCoder.payload(from: targetRow(id: 2, text: "oldest")),
                           modifiedAt: base.addingTimeInterval(100)),
                dataRecord(kind: .target, id: "3",
                           payload: try RowPayloadCoder.payload(from: targetRow(id: 3, text: "middle")),
                           modifiedAt: base.addingTimeInterval(200))
            ],
            deletedRecordNames: [],
            newToken: CloudChangeToken(value: 1)
        ))
        try store.indexPending()

        let newest = try store.fetchAll(ProbeRow.self, kind: .target, sort: .newestFirst)
        XCTAssertEqual(newest.map(\.id), [1, 3, 2])

        let oldest = try store.fetchAll(ProbeRow.self, kind: .target, sort: .oldestFirst)
        XCTAssertEqual(oldest.map(\.id), [2, 3, 1])

        let byName = try store.fetchAll(ProbeRow.self, kind: .target, sort: .recordName)
        XCTAssertEqual(byName.map(\.id), [1, 2, 3])

        // Default (no explicit sort) must stay newestFirst — the behavior
        // every existing call site relies on.
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).map(\.id), [1, 3, 2])
    }

    /// Pins the `, record_name` tie-break half of the time-based sorts: two
    /// records sharing one modifiedAt must order by record_name in BOTH
    /// directions — a regression dropping the secondary key ships undetected
    /// by testFetchAllSortOrdersDiffer (its stamps are all distinct).
    func testFetchAllTimeSortsTieBreakByRecordName() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let stamp = Date(timeIntervalSince1970: 1_720_000_000)
        try store.apply(CloudChangeBatch(
            changed: [
                dataRecord(kind: .target, id: "9",
                           payload: try RowPayloadCoder.payload(from: targetRow(id: 9, text: "tie-b")),
                           modifiedAt: stamp),
                dataRecord(kind: .target, id: "8",
                           payload: try RowPayloadCoder.payload(from: targetRow(id: 8, text: "tie-a")),
                           modifiedAt: stamp)
            ],
            deletedRecordNames: [],
            newToken: CloudChangeToken(value: 1)
        ))
        try store.indexPending()

        // Same timestamp → record_name ("target-8" < "target-9") decides,
        // identically for both time-based directions.
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target, sort: .newestFirst).map(\.id), [8, 9])
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target, sort: .oldestFirst).map(\.id), [8, 9])
    }

    // MARK: - Relay records ignored

    func testApplyIgnoresRelayZoneRecords() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let relay = CloudRecord(
            recordName: "action-R1",
            zone: .relay,
            kind: "action",
            modifiedAt: Date(),
            payload: Data("{}".utf8)
        )
        let data = try dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "kept")))
        try store.apply(CloudChangeBatch(changed: [relay, data], deletedRecordNames: [], newToken: CloudChangeToken(value: 2)))
        try store.indexPending()

        let names = try store.reader.read { db in
            try String.fetchAll(db, sql: "SELECT plain_name FROM slice_records ORDER BY plain_name")
        }
        XCTAssertEqual(names, ["target-1"])
        // Token still persisted — ignoring relay records is not an error.
        XCTAssertEqual(try store.storedToken(), CloudChangeToken(value: 2))
    }

    func testHydratorNeverReadsRelayZone() async throws {
        let transport = InMemoryCloudTransport()
        let relay = CloudRecord(
            recordName: "chat-1",
            zone: .relay,
            kind: "chat_message",
            modifiedAt: Date(),
            payload: Data("{}".utf8)
        )
        try await transport.save([relay])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)

        let result = try await hydrator.hydrateOnce()
        XCTAssertEqual(result.applied, 0)
        XCTAssertEqual(result.deleted, 0)
        let count = try await store.reader.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0
        }
        XCTAssertEqual(count, 0)
    }

    // MARK: - Corrupt payloads

    func testCorruptPayloadIsSkippedCountedAndDoesNotWedgeHydration() async throws {
        let transport = InMemoryCloudTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "1", payload: Data("not json".utf8)),
            dataRecord(kind: .target, id: "2", payload: try RowPayloadCoder.payload(from: targetRow(id: 2, text: "good")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)

        // apply stores payload blobs without decoding, so a corrupt payload
        // never fails the batch — corruption surfaces (and is skipped) at read.
        let first = try await hydrator.hydrateOnce()
        XCTAssertEqual(first.applied, 2)

        let targets = try store.fetchAll(ProbeRow.self, kind: .target)
        XCTAssertEqual(targets.count, 1)
        XCTAssertEqual(targets[0].text, "good")
        XCTAssertEqual(store.corruptCount(), 1)

        // Re-fetching the same persistently-corrupt row must not inflate the
        // distinct count (nor re-log) — corruptCount tracks record_names.
        _ = try store.fetchAll(ProbeRow.self, kind: .target)
        XCTAssertEqual(store.corruptCount(), 1)

        // The token advanced past the corrupt record: hydration is not wedged.
        let second = try await hydrator.hydrateOnce()
        XCTAssertEqual(second.applied, 0)
    }

    // MARK: - ValueObservation

    func testValueObservationFiresAfterApply() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let observed = expectation(description: "observation sees the applied row")
        let observation = ValueObservation.tracking { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0
        }
        let cancellable = observation.start(
            in: store.reader,
            onError: { XCTFail("observation error: \($0)") },
            onChange: { count in
                if count == 1 { observed.fulfill() }
            }
        )
        defer { cancellable.cancel() }

        let record = try dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "observed")))
        try store.apply(CloudChangeBatch(changed: [record], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        wait(for: [observed])
    }

    // MARK: - Compaction

    /// Spy: delegates transport calls to InMemoryCloudTransport, records compact().
    private actor CompactSpyTransport: CompactingTransport {
        private let inner = InMemoryCloudTransport()
        private(set) var compactCalls: [(zone: CloudZoneID, keepSince: Int)] = []

        func save(_ records: [CloudRecord]) async throws {
            try await inner.save(records)
        }

        func delete(recordNames: [String], in zone: CloudZoneID) async throws {
            try await inner.delete(recordNames: recordNames, in: zone)
        }

        func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
            try await inner.changes(in: zone, since: token)
        }

        func compact(in zone: CloudZoneID, keepSince token: CloudChangeToken) async throws {
            compactCalls.append((zone: zone, keepSince: token.value))
        }
    }

    func testHydrateCompactsDataZoneAfterApply() async throws {
        let transport = CompactSpyTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "compacted")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)
        _ = try await hydrator.hydrateOnce()

        // Compaction floor must be the token the replica just persisted:
        // .data only (relay retention belongs to desktop hygiene), and only
        // after apply succeeded.
        let calls = await transport.compactCalls
        XCTAssertEqual(calls.count, 1)
        XCTAssertEqual(calls[0].zone, .data)
        XCTAssertEqual(calls[0].keepSince, try XCTUnwrap(store.storedToken()).value)
    }

    /// A spy whose load the test says is still running (a relay pull mid-way, #2758).
    private actor LoadingCompactSpyTransport: CompactingTransport, InitialLoadReporting {
        private let inner = InMemoryCloudTransport()
        private(set) var compactCalls = 0
        var complete = false
        func finish() { complete = true }
        func save(_ records: [CloudRecord]) async throws { try await inner.save(records) }
        func delete(recordNames: [String], in zone: CloudZoneID) async throws {
            try await inner.delete(recordNames: recordNames, in: zone)
        }
        func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
            try await inner.changes(in: zone, since: token)
        }
        func compact(in zone: CloudZoneID, keepSince token: CloudChangeToken) async throws { compactCalls += 1 }
        func dataLoadComplete() async -> Bool { complete }
    }

    /// A page applied while the pull still reads (#2758) is stored but not compacted: a later page's download may
    /// already have replaced a consumed record's stash file. The first cycle after the load compacts.
    func testHydrateMidLoadAppliesAndCompactsOnceTheLoadEnds() async throws {
        let transport = LoadingCompactSpyTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "page")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)
        _ = try await hydrator.hydrateOnce()
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).first?.text, "page")
        var calls = await transport.compactCalls
        XCTAssertEqual(calls, 0, "no compaction while the load runs")

        // The last page was consumed mid-load: the cycle after the load finds nothing new and still compacts, once.
        await transport.finish()
        _ = try await hydrator.hydrateOnce()
        calls = await transport.compactCalls
        XCTAssertEqual(calls, 1, "the cycle after the load compacts what the load consumed")
        _ = try await hydrator.hydrateOnce()
        calls = await transport.compactCalls
        XCTAssertEqual(calls, 1, "nothing owed after that")
    }

    // MARK: - Pull hook

    func testPullHookRunsBeforeChangesAreRead() async throws {
        let transport = InMemoryCloudTransport()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let record = try dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "pulled")))
        // The pull hook lands the record; hydrateOnce sees it in the same
        // cycle only if pull ran before changes().
        let hydrator = ReplicaHydrator(transport: transport, store: store) {
            try await transport.save([record])
        }
        let result = try await hydrator.hydrateOnce()
        XCTAssertEqual(result.applied, 1)
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).first?.text, "pulled")
    }

    // MARK: - Monotonic apply guard

    func testApplyDropsStaleBatchAndKeepsNewerPayload() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let v2 = try dataRecord(kind: .target, id: "1",
                                payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "v2")))
        XCTAssertTrue(try store.apply(CloudChangeBatch(changed: [v2], deletedRecordNames: [], newToken: CloudChangeToken(value: 5))))
        try store.indexPending()

        // A later-arriving OLDER batch (token 3 <= stored 5) with an earlier
        // version of the same record must be dropped wholesale.
        let v1 = try dataRecord(kind: .target, id: "1",
                                payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "v1")))
        XCTAssertFalse(try store.apply(CloudChangeBatch(changed: [v1], deletedRecordNames: [], newToken: CloudChangeToken(value: 3))))

        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).first?.text, "v2")
        XCTAssertEqual(try store.storedToken(), CloudChangeToken(value: 5))
    }

    // MARK: - Per-kind change stamps

    /// Mobile E2E: a stored version is readable only once indexed, so the
    /// stamp moves when `indexPending` opens it (one bump per kind per
    /// pass), and at apply only for a deletion.
    func testApplyBumpsTheStampsOfTheKindsItTouchesOnly() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let kinds: [SliceKind] = [.target, .heartbeat, .calendarEvent]
        func versions() throws -> [SliceKind: Int64] {
            try store.reader.read { db in try store.kindVersions(kinds, from: db) }
        }
        XCTAssertEqual(try versions(), [.target: 0, .heartbeat: 0, .calendarEvent: 0], "never written reads 0")

        let beat = try dataRecord(kind: .heartbeat, id: "mac", payload: Data("{}".utf8))
        try store.apply(CloudChangeBatch(changed: [beat], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        XCTAssertEqual(try versions(), [.target: 0, .heartbeat: 0, .calendarEvent: 0], "not readable before indexing")
        try store.indexPending()
        XCTAssertEqual(try versions(), [.target: 0, .heartbeat: 1, .calendarEvent: 0])

        let target = try dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "a")))
        let other = try dataRecord(kind: .target, id: "2", payload: try RowPayloadCoder.payload(from: targetRow(id: 2, text: "b")))
        try store.apply(CloudChangeBatch(
            changed: [target, other], deletedRecordNames: [beat.recordName, "never-stored"], newToken: CloudChangeToken(value: 2)
        ))
        XCTAssertEqual(
            try versions(), [.target: 0, .heartbeat: 2, .calendarEvent: 0],
            "a delete bumps its record's kind at apply; an unknown name bumps nothing"
        )
        try store.indexPending()
        XCTAssertEqual(try versions(), [.target: 1, .heartbeat: 2, .calendarEvent: 0], "one bump per kind per indexing pass")

        let stale = try dataRecord(kind: .calendarEvent, id: "e", payload: Data("{}".utf8))
        XCTAssertFalse(try store.apply(CloudChangeBatch(changed: [stale], deletedRecordNames: [], newToken: CloudChangeToken(value: 2))))
        try store.indexPending()
        XCTAssertEqual(try versions()[.calendarEvent], 0, "a dropped stale batch bumps nothing")
    }

    /// Review Focus 1 with the stamps: rows stored while the keychain is
    /// locked bump nothing until the unlock's indexing opens them.
    func testRowsStoredWhileLockedBumpTheirStampAtTheUnlocksIndexing() throws {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let target = try dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "a")))
        keys.isLocked = true
        try store.apply(CloudChangeBatch(changed: [target], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        try store.indexPending()
        XCTAssertEqual(try store.reader.read { db in try store.kindVersions([.target], from: db) }[.target], 0)

        keys.isLocked = false
        try store.indexPending()
        XCTAssertEqual(try store.reader.read { db in try store.kindVersions([.target], from: db) }[.target], 1)
    }

    /// A list read that skips a row it cannot open for the keys moves
    /// `keyRefusalCount` (the phone's decode cache keeps nothing from it).
    func testAListReadThatSkipsALockedRowCountsAKeyRefusal() throws {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let target = try dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "a")))
        try store.apply(CloudChangeBatch(changed: [target], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        try store.indexPending()

        let before = ReplicaStore.keyRefusalCount
        let unlocked = try store.reader.read { db in try store.payloads(of: .target, from: db) }
        XCTAssertEqual(unlocked.count, 1)

        keys.isLocked = true
        let locked = try store.reader.read { db in try store.payloads(of: .target, from: db) }
        XCTAssertTrue(locked.isEmpty)
        XCTAssertGreaterThan(ReplicaStore.keyRefusalCount, before)
    }

    /// #2574: a single-record read refused for the keys throws `locked` and moves `keyRefusalCount` too, so a
    /// decode cache keeps nothing it read while locked (the phone's grant would stay empty after the unlock).
    func testASingleRecordReadRefusedForTheKeysCountsAKeyRefusal() throws {
        let keys = try TestE2E.phoneStore()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let target = try dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "a")))
        try store.apply(CloudChangeBatch(changed: [target], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        try store.indexPending()
        let name = SliceKind.target.recordName(id: "1")
        XCTAssertNotNil(try store.reader.read { db in try store.payload(forRecordName: name, from: db) })

        keys.isLocked = true
        let before = ReplicaStore.keyRefusalCount
        XCTAssertThrowsError(try store.reader.read { db in try store.payload(forRecordName: name, from: db) }) { error in
            XCTAssertEqual(error as? KeyStoreError, .locked)
        }
        XCTAssertGreaterThan(ReplicaStore.keyRefusalCount, before)
    }

    // MARK: - Reentrancy coalescing

    /// Transport whose `changes` blocks on an external gate and counts calls,
    /// so two concurrent hydrate cycles can be forced to overlap.
    private actor GatedTransport: CloudSyncTransport {
        private let inner = InMemoryCloudTransport()
        private(set) var changesCalls = 0
        private var waiters: [CheckedContinuation<Void, Never>] = []
        /// Told on every `changes` entry (a second one means the cycles did not coalesce).
        private var onChanges: @Sendable () -> Void = {}

        func observeChanges(_ observer: @escaping @Sendable () -> Void) { onChanges = observer }

        func seed(_ records: [CloudRecord]) async throws { try await inner.save(records) }

        private var isOpen = false

        func openGate() {
            isOpen = true
            for waiter in waiters { waiter.resume() }
            waiters.removeAll()
        }

        func save(_ records: [CloudRecord]) async throws { try await inner.save(records) }
        func delete(recordNames: [String], in zone: CloudZoneID) async throws {
            try await inner.delete(recordNames: recordNames, in: zone)
        }

        func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
            changesCalls += 1
            onChanges()
            if !isOpen { await withCheckedContinuation { waiters.append($0) } }
            return try await inner.changes(in: zone, since: token)
        }
    }

    /// What a coalescing test sees while both calls start.
    private enum CycleStep { case joined, changes, waitedOut }

    func testConcurrentHydrateOnceCoalescesIntoOneCycle() async throws {
        let transport = GatedTransport()
        try await transport.seed([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "gated")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)
        let (steps, step) = AsyncStream.makeStream(of: CycleStep.self)
        await hydrator.observeJoins { step.yield(.joined) }
        await transport.observeChanges { step.yield(.changes) }

        async let first = hydrator.hydrateOnce()
        async let second = hydrator.hydrateOnce()
        // The gate opens once one call joined the other's running cycle, or (coalescing broken) once both cycles
        // reached `changes`: either way the assertions below run instead of the test hanging.
        var changesSeen = 0
        for await seen in steps {
            if seen == .joined { break }
            changesSeen += 1
            if changesSeen == 2 { break }
        }
        await transport.openGate()

        let (a, b) = try await (first, second)
        XCTAssertEqual(a.applied, b.applied)
        // Coalesced: exactly one real cycle ran, so changes() was hit once.
        let calls = await transport.changesCalls
        XCTAssertEqual(calls, 1)
    }

    /// A fetch's hydrate after its pull never joins a cycle already running: that one may have read its batch before
    /// the pull buffered, so the fetch would return with records unapplied (#1795). It waits it out and runs its own.
    func testHydrateFreshRunsItsOwnCycleAfterTheRunningOne() async throws {
        let transport = GatedTransport()
        try await transport.seed([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "gated")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)
        let (steps, step) = AsyncStream.makeStream(of: CycleStep.self)
        await hydrator.observeJoins { step.yield(.joined) }
        await hydrator.observeWaitOuts { step.yield(.waitedOut) }
        await transport.observeChanges { step.yield(.changes) }

        async let running = hydrator.hydrateOnce()
        var seen = steps.makeAsyncIterator()
        let entered = await seen.next()
        XCTAssertEqual(entered, .changes, "the running cycle is inside changes")
        async let fresh = hydrator.hydrateFresh()
        // The gate opens once the fresh hydrate waited the cycle out, or (broken) joined it: no hang either way.
        let second = await seen.next()
        XCTAssertEqual(second, .waitedOut, "never joined")
        await transport.openGate()

        let (_, freshCounts) = try await (running, fresh)
        let calls = await transport.changesCalls
        XCTAssertEqual(calls, 2, "the fresh hydrate ran a cycle of its own")
        XCTAssertEqual(freshCounts.applied, 1, "the waited-out cycle's record counts, so a fetch reports new data")
    }

    // MARK: - DatabasePool (production mechanism) path

    @MainActor
    func testHydrateAndObserveOnDatabasePoolPath() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("replica-pool-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let transport = InMemoryCloudTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "on disk")))
        ])
        let store = try ReplicaStore(path: dir.appendingPathComponent("replica.sqlite").path, opener: TestE2E.opener())

        let observed = expectation(description: "pool observation sees the row")
        // The hydrate cycle writes twice (apply, then indexPending), so the count can be seen as 1 twice.
        observed.assertForOverFulfill = false
        let observation = ValueObservation.tracking { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0
        }
        let cancellable = observation.start(
            in: store.reader,
            onError: { XCTFail("observation error: \($0)") },
            onChange: { if $0 == 1 { observed.fulfill() } }
        )
        defer { cancellable.cancel() }

        let hydrator = ReplicaHydrator(transport: transport, store: store)
        _ = try await hydrator.hydrateOnce()

        await fulfillment(of: [observed])
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).first?.text, "on disk")
    }

    /// The exact scenario ReplicaObserver drives: a ValueObservation whose
    /// tracking closure calls `fetchAll(_:kind:from:)` on the closure's OWN
    /// pool-reader `db`. The old code nested `fetchAll(_:kind:)` (which opens
    /// `writer.read`) inside the closure and trapped on DatabasePool
    /// reentrancy. This asserts the overload does NOT trap and DOES track the
    /// region — the observation fires with the decoded model after apply.
    func testObservationDecodesViaFromDbOverloadOnPoolPath() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("replica-pool-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let store = try ReplicaStore(path: dir.appendingPathComponent("replica.sqlite").path, opener: TestE2E.opener())

        let observed = expectation(description: "observation decodes the applied target")
        // Tracking closure decodes on its own db — NOT store.fetchAll(_:kind:),
        // which would open a nested writer.read and fatalError on the pool.
        let observation = ValueObservation.tracking { db -> [ProbeRow] in
            try store.fetchAll(ProbeRow.self, kind: .target, from: db)
        }
        let cancellable = observation.start(
            in: store.reader,
            scheduling: .async(onQueue: .main),
            onError: { XCTFail("observation error: \($0)") },
            onChange: { targets in
                if targets.first?.text == "observed via from-db" { observed.fulfill() }
            }
        )
        defer { cancellable.cancel() }

        let record = try dataRecord(kind: .target, id: "1",
                                    payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "observed via from-db")))
        try store.apply(CloudChangeBatch(changed: [record], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        try store.indexPending()

        await fulfillment(of: [observed])
    }

    // MARK: - Compaction failure is non-fatal

    private actor ThrowingCompactTransport: CompactingTransport {
        private let inner = InMemoryCloudTransport()
        struct CompactError: Error {}

        func seed(_ records: [CloudRecord]) async throws { try await inner.save(records) }
        func save(_ records: [CloudRecord]) async throws { try await inner.save(records) }
        func delete(recordNames: [String], in zone: CloudZoneID) async throws {
            try await inner.delete(recordNames: recordNames, in: zone)
        }
        func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
            try await inner.changes(in: zone, since: token)
        }
        func compact(in zone: CloudZoneID, keepSince token: CloudChangeToken) async throws {
            throw CompactError()
        }
    }

    func testCompactionFailureDoesNotFailAppliedCycle() async throws {
        let transport = ThrowingCompactTransport()
        try await transport.seed([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "applied")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let hydrator = ReplicaHydrator(transport: transport, store: store)

        // compact throws, but the cycle already applied — it must succeed.
        let result = try await hydrator.hydrateOnce()
        XCTAssertEqual(result.applied, 1)
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).first?.text, "applied")
    }

    // MARK: - onRecordsApplied hook (Plan 6 Task 4)

    /// Thread-safe collector for hook payloads fired from the actor's
    /// @Sendable callback.
    private final class HookLog: @unchecked Sendable {
        private let batches = OSAllocatedUnfairLock(initialState: [[AppliedSliceRecord]]())
        func append(_ records: [AppliedSliceRecord]) {
            batches.withLock { $0.append(records) }
        }
        var all: [[AppliedSliceRecord]] { batches.withLock { $0 } }
    }

    /// The hook fires exactly once per applied batch, carrying ONLY the
    /// data-zone records of kinds this build knows — relay records and
    /// unknown future kinds are excluded (the app cannot render them, so it
    /// must not alert about them) — with notifyLevel/modifiedAt passed through.
    func testOnRecordsAppliedFiresOncePerBatchWithOnlyKnownDataRecords() async throws {
        let transport = InMemoryCloudTransport()
        let urgentAt = Date(timeIntervalSince1970: 1_720_000_100)
        try await transport.save([
            dataRecord(kind: .inboxItem, id: "3",
                       payload: try RowPayloadCoder.payload(from: inboxRow(id: 3, snippet: "check the deploy")),
                       notifyLevel: "urgent", modifiedAt: urgentAt),
            dataRecord(kind: .target, id: "7",
                       payload: try RowPayloadCoder.payload(from: targetRow(id: 7, text: "untagged"))),
            // Excluded from the hook: a relay-zone record …
            CloudRecord(recordName: "action-r1", zone: .relay, kind: "action",
                        modifiedAt: urgentAt, payload: Data()),
            // … and a data-zone record of a kind this build does not know
            // (it still lands in slice_records, but never in the hook).
            TestE2E.sealedDataRecord(
                CloudRecord(recordName: "future_thing-1", zone: .data, kind: "future_thing", modifiedAt: urgentAt, payload: Data()),
                seq: 99)
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let log = HookLog()
        // A local, not a literal argument: trailing-closure syntax would
        // forward-scan onto `pull` and fail to type-check.
        let hook: @Sendable ([AppliedSliceRecord]) -> Void = { log.append($0) }
        let hydrator = ReplicaHydrator(transport: transport, store: store, onRecordsApplied: hook)

        _ = try await hydrator.hydrateOnce()

        XCTAssertEqual(log.all.count, 1, "the hook must fire exactly once per applied batch")
        let records = try XCTUnwrap(log.all.first)
        XCTAssertEqual(
            Set(records.map(\.recordName)),
            [SliceKind.inboxItem.recordName(id: "3"), SliceKind.target.recordName(id: "7")]
        )
        let urgent = try XCTUnwrap(records.first { $0.kind == .inboxItem })
        XCTAssertEqual(urgent.notifyLevel, "urgent")
        XCTAssertEqual(urgent.modifiedAt, urgentAt)
        let untagged = try XCTUnwrap(records.first { $0.kind == .target })
        XCTAssertNil(untagged.notifyLevel)

        // A cycle that applies nothing (no new events) must not fire.
        _ = try await hydrator.hydrateOnce()
        XCTAssertEqual(log.all.count, 1)
    }

    /// Transport that ignores `since` and always replays the same batch with
    /// an old token — the shape of a stale/overlapping read.
    private struct StaleReplayTransport: CloudSyncTransport {
        let record: CloudRecord
        func save(_ records: [CloudRecord]) async throws {}
        func delete(recordNames: [String], in zone: CloudZoneID) async throws {}
        func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
            CloudChangeBatch(changed: [record], deletedRecordNames: [], newToken: CloudChangeToken(value: 1))
        }
    }

    /// Monotonic-guard interplay: a record-carrying batch DROPPED by the
    /// store's guard (stale token) applies nothing — and the hook must stay
    /// silent, because none of its records actually landed.
    func testOnRecordsAppliedStaysSilentForStaleDroppedBatch() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        // Advance the stored token past the replayed batch's token 1.
        try store.apply(CloudChangeBatch(changed: [], deletedRecordNames: [], newToken: CloudChangeToken(value: 5)))

        let stale = try dataRecord(kind: .inboxItem, id: "9",
                                   payload: try RowPayloadCoder.payload(from: inboxRow(id: 9, snippet: "old news")),
                                   notifyLevel: "urgent")
        let log = HookLog()
        let hook: @Sendable ([AppliedSliceRecord]) -> Void = { log.append($0) }
        let hydrator = ReplicaHydrator(
            transport: StaleReplayTransport(record: stale),
            store: store,
            onRecordsApplied: hook
        )

        let result = try await hydrator.hydrateOnce()
        XCTAssertEqual(result.applied, 0)
        XCTAssertTrue(log.all.isEmpty, "a dropped stale batch must not fire the hook")
        XCTAssertTrue(try store.fetchAll(ProbeRow.self, kind: .inboxItem).isEmpty)
    }

    // MARK: - Last-alerted watermark (Plan 6 Task 4)

    /// The notification dedup watermark round-trips through replica_meta:
    /// nil until first set (the "never alerted" state the coordinator's
    /// initial-hydrate suppression keys on), then exact-value reads.
    func testLastAlertedWatermarkRoundTrip() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        XCTAssertNil(try store.lastAlertedWatermark(), "a fresh replica has never alerted")

        let mark = Date(timeIntervalSince1970: 1_720_000_123.5)
        try store.setLastAlertedWatermark(mark)
        XCTAssertEqual(try store.lastAlertedWatermark()?.timeIntervalSince1970, mark.timeIntervalSince1970)

        let newer = mark.addingTimeInterval(60)
        try store.setLastAlertedWatermark(newer)
        XCTAssertEqual(try store.lastAlertedWatermark()?.timeIntervalSince1970, newer.timeIntervalSince1970)
    }

    // MARK: - Loop

    func testStartLoopHydratesAndStopCancels() async throws {
        let transport = InMemoryCloudTransport()
        try await transport.save([
            dataRecord(kind: .target, id: "1", payload: try RowPayloadCoder.payload(from: targetRow(id: 1, text: "looped")))
        ])
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let (applied, didApply) = AsyncStream.makeStream(of: Void.self)
        let onApplied: @Sendable ([AppliedSliceRecord]) -> Void = { _ in didApply.yield() }
        let hydrator = ReplicaHydrator(transport: transport, store: store, onRecordsApplied: onApplied)

        await hydrator.start(interval: .milliseconds(10))
        for await _ in applied { break }
        await hydrator.stop()
        XCTAssertEqual(try store.fetchAll(ProbeRow.self, kind: .target).count, 1)
    }

    // MARK: - Suspension (0xdead10cc)

    /// A replica opened with `observesSuspension` refuses writes while GRDB's
    /// suspension is posted and takes them again after the resume; one
    /// opened without it ignores both.
    func testASuspendedReplicaRefusesWritesUntilResumed() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("replica-suspend-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock {
            NotificationCenter.default.post(name: Database.resumeNotification, object: nil)
            try? FileManager.default.removeItem(at: dir)
        }
        let observing = try ReplicaStore(
            path: dir.appendingPathComponent("observing.sqlite").path, opener: TestE2E.opener(), observesSuspension: true)
        let plain = try ReplicaStore(path: dir.appendingPathComponent("plain.sqlite").path, opener: TestE2E.opener())

        let write: (ReplicaStore) throws -> Void = { store in
            try store.writer.write { db in
                try db.execute(sql: "INSERT OR REPLACE INTO replica_meta (key, value) VALUES ('probe', '1')")
            }
        }

        NotificationCenter.default.post(name: Database.suspendNotification, object: nil)
        XCTAssertThrowsError(try write(observing), "a suspended replica takes no write lock")
        XCTAssertNoThrow(try write(plain), "only the observing replica is suspended")

        NotificationCenter.default.post(name: Database.resumeNotification, object: nil)
        XCTAssertNoThrow(try write(observing))
    }

    // MARK: - Phone recordings ledger upgrade

    /// A replica written before `event_id` existed opens with its ledger
    /// intact and the column added in place.
    func testOlderPhoneRecordingsLedgerGainsEventID() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("replica-upgrade-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("replica.sqlite").path
        try await DatabaseQueue(path: path).write { db in
            try db.execute(sql: """
                CREATE TABLE phone_recordings (
                    recording_id TEXT PRIMARY KEY, file_path TEXT NOT NULL,
                    started_at REAL NOT NULL, ended_at REAL NOT NULL, duration_sec INTEGER NOT NULL,
                    title_hint TEXT, sample_format TEXT NOT NULL, state TEXT NOT NULL, error_message TEXT
                );
                INSERT INTO phone_recordings VALUES ('old', '/tmp/old.m4a', 0, 60, 60, NULL, 'aac-64k-mono', 'waiting', NULL);
                """)
        }
        let store = try ReplicaStore(path: path, opener: TestE2E.opener())
        let rows = try store.phoneRecordings()
        XCTAssertEqual(rows.map(\.id), ["old"])
        XCTAssertNil(rows.first?.eventID)
        // The upload backoff and the auto-finish mark start empty.
        XCTAssertEqual(rows.first?.uploadAttempts, 0)
        XCTAssertNil(rows.first?.lastAttemptAt)
        XCTAssertEqual(rows.first?.autoFinished, false)

        let audio = dir.appendingPathComponent("new.m4a")
        try Data(repeating: 1, count: 16).write(to: audio)
        let ended = Date()
        let uploader = RecordingUploader(transport: TestE2E.phoneTransport(try TestE2E.phone()), store: store)
        let registered = try await uploader.register(
            fileURL: audio, startedAt: ended.addingTimeInterval(-30), endedAt: ended, titleHint: nil, eventID: "evt-1"
        )
        let recording = try XCTUnwrap(registered)
        XCTAssertEqual(try store.phoneRecording(id: recording.id)?.eventID, "evt-1")
    }

    /// A replica written before the overlay kept an echo's reason, result,
    /// echo status and (mobile E2E) wire name gains the columns in place.
    /// Rewritten for E2E: its rows held plaintext actions for a pre-E2E hub
    /// (the hard cut removed it), so they are dropped instead of kept.
    func testOlderPendingActionsTableGainsTheNewColumnsAndDropsPlaintextRows() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("replica-pending-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("replica.sqlite").path
        let old = ActionRequestPayload(id: "old", kind: .targetDone, entityID: "1", createdAt: Date(timeIntervalSince1970: 1_000))
        let payload = try RelayCoder.makeEncoder().encode(old)
        try await DatabaseQueue(path: path).write { db in
            try db.execute(sql: """
                CREATE TABLE pending_actions (
                    action_id TEXT PRIMARY KEY, kind TEXT NOT NULL, entity_record_name TEXT,
                    payload BLOB NOT NULL, created_at REAL NOT NULL,
                    state TEXT NOT NULL CHECK(state IN ('pending','failed')), error_message TEXT
                );
                """)
            try db.execute(
                sql: "INSERT INTO pending_actions VALUES ('old', 'target_done', 'target-1', ?, 1000, 'failed', 'boom')",
                arguments: [payload]
            )
        }
        let store = try ReplicaStore(path: path, opener: TestE2E.opener())
        XCTAssertTrue(try store.pendingActions().isEmpty)
        let columns = try await store.reader.read { db in try db.columns(in: "pending_actions").map(\.name) }
        XCTAssertTrue(Set(columns).isSuperset(of: ["reason", "result", "echo_status", "wire_name"]), "\(columns)")
        // A second open leaves the (now current) table alone.
        XCTAssertTrue(try ReplicaStore(path: path, opener: TestE2E.opener()).pendingActions().isEmpty)
    }

    /// A ledger whose CHECK predates the `recording` state is rebuilt with
    /// its rows and marks, and then accepts a capture's row.
    func testLedgerWithoutTheRecordingStateIsRebuiltKeepingRowsAndMarks() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("replica-check-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("replica.sqlite").path
        try await DatabaseQueue(path: path).write { db in
            try db.execute(sql: """
                CREATE TABLE phone_recordings (
                    recording_id TEXT PRIMARY KEY, file_path TEXT NOT NULL,
                    started_at REAL NOT NULL, ended_at REAL NOT NULL, duration_sec INTEGER NOT NULL,
                    title_hint TEXT, sample_format TEXT NOT NULL,
                    state TEXT NOT NULL CHECK(state IN ('waiting','uploading','delivered','failed')),
                    error_message TEXT, event_id TEXT
                );
                CREATE TABLE phone_recording_marks (
                    recording_id TEXT NOT NULL REFERENCES phone_recordings(recording_id) ON DELETE CASCADE,
                    offset_sec INTEGER NOT NULL CHECK(offset_sec >= 0),
                    PRIMARY KEY (recording_id, offset_sec)
                );
                INSERT INTO phone_recordings VALUES ('old', '/tmp/old.m4a', 0, 60, 60, NULL, 'aac-64k-mono', 'delivered', NULL, 'evt-1');
                INSERT INTO phone_recording_marks VALUES ('old', 12);
                """)
        }
        let store = try ReplicaStore(path: path, opener: TestE2E.opener())
        XCTAssertEqual(try store.phoneRecordings().map(\.id), ["old"])
        XCTAssertEqual(try store.phoneRecordings().first?.eventID, "evt-1")
        XCTAssertEqual(try store.phoneRecordingMarks(id: "old"), [12], "the rebuild must not cascade into the marks")

        let audio = dir.appendingPathComponent("new.m4a")
        try Data(repeating: 1, count: 16).write(to: audio)
        let uploader = RecordingUploader(transport: TestE2E.phoneTransport(try TestE2E.phone()), store: store)
        let row = try await uploader.beginCapture(fileURL: audio, startedAt: Date(), titleHint: nil, eventID: nil)
        XCTAssertEqual(try store.phoneRecording(id: row.id)?.state, .recording)

        try store.removePhoneRecording(id: "old")
        XCTAssertTrue(try store.phoneRecordingMarks(id: "old").isEmpty)
        // A second open finds the new CHECK and leaves the table alone.
        XCTAssertEqual(try ReplicaStore(path: path, opener: TestE2E.opener()).phoneRecording(id: row.id)?.state, .recording)
    }
}
