import Foundation
import GRDB
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerKit
@testable import WatchtowerSync

/// `OrchestratorSetupReader` feeds `WatchmanSettingsCenter` from the replica (orchestrator spec §5): the current
/// `orchestrator_setup` record at once, then each new one; no record reads as nil; a released token stops.
@MainActor
final class WatchmanSetupReadingTests: XCTestCase {
    private let stamp = Date(timeIntervalSince1970: 1_765_000_000)
    private var token = 0

    private func record(workbench: Int64 = 7, goal: String, seq: UInt64) throws -> CloudRecord {
        let kind = SliceKind.orchestratorSetup
        return try TestE2E.sealedDataRecord(
            CloudRecord(
                recordName: kind.recordName(id: String(workbench)), zone: .data, kind: kind.rawValue,
                modifiedAt: stamp, payload: WatchmanTestPhone.payload(goal: goal)
            ),
            seq: seq
        )
    }

    private func apply(_ records: [CloudRecord], to store: ReplicaStore, deleted: [String] = []) throws {
        token += 1
        try store.apply(CloudChangeBatch(
            changed: records, deletedRecordNames: deleted, newToken: CloudChangeToken(value: token)
        ))
        _ = try store.indexPending()
    }

    private func goals(_ seen: [Data?]) -> [String?] {
        seen.map { payload in payload.flatMap { try? WatchmanSetup.decode(payload: $0).goal } }
    }

    /// Each value the reader delivers, awaited in order: later ones arrive on the main queue after a write.
    private final class Seen {
        private(set) var all: [Data?] = []
        private var stream: AsyncStream<Data?>.Iterator
        private let push: AsyncStream<Data?>.Continuation

        init() {
            let (stream, push) = AsyncStream<Data?>.makeStream()
            self.stream = stream.makeAsyncIterator()
            self.push = push
        }

        func take(_ payload: Data?) {
            all.append(payload)
            push.yield(payload)
        }

        func next() async -> Data? {
            guard let payload = await stream.next() else { return nil }
            return payload
        }
    }

    func testCurrentRecordAtOnceThenEachNewOne() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try apply([record(goal: "Ship billing", seq: 1)], to: store)
        let reader = OrchestratorSetupReader(store: store)
        let seen = Seen()
        let held = reader.observeSetup(workbenchID: 7) { seen.take($0) }

        XCTAssertEqual(goals(seen.all), ["Ship billing"], "the current record comes at once")
        _ = await seen.next()
        try apply([record(goal: "Ship invoices", seq: 2)], to: store)
        _ = await seen.next()
        XCTAssertEqual(goals(seen.all), ["Ship billing", "Ship invoices"])
        try apply([record(workbench: 8, goal: "Another project", seq: 3)], to: store)
        try apply([record(goal: "Ship receipts", seq: 4)], to: store)
        _ = await seen.next()
        XCTAssertEqual(
            goals(seen.all), ["Ship billing", "Ship invoices", "Ship receipts"],
            "another workbench's record is not this one"
        )
        withExtendedLifetime(held) {}
    }

    func testNoRecordReadsNil() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let seen = Seen()
        let held = OrchestratorSetupReader(store: store).observeSetup(workbenchID: 7) { seen.take($0) }
        XCTAssertEqual(seen.all, [nil])
        _ = await seen.next()

        try apply([record(goal: "Ship billing", seq: 1)], to: store)
        _ = await seen.next()
        let wire = try TestE2E.hubTransport().wireName(plain: SliceKind.orchestratorSetup.recordName(id: "7"), zone: .data)
        try apply([], to: store, deleted: [wire])
        _ = await seen.next()
        XCTAssertEqual(goals(seen.all), [nil, "Ship billing", nil], "a deleted record reads nil again")
        withExtendedLifetime(held) {}
    }

    /// A garbled record reaches the model as it is: its decode, not the reader, refuses it and keeps the last one.
    func testGarbledRecordIsPassedOn() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let kind = SliceKind.orchestratorSetup
        let garbled = try TestE2E.sealedDataRecord(
            CloudRecord(
                recordName: kind.recordName(id: "7"), zone: .data, kind: kind.rawValue, modifiedAt: stamp,
                payload: Data("{\"workbench_id\":7,".utf8)
            ),
            seq: 1
        )
        try apply([garbled], to: store)
        let seen = Seen()
        let held = OrchestratorSetupReader(store: store).observeSetup(workbenchID: 7) { seen.take($0) }
        XCTAssertEqual(seen.all, [Data("{\"workbench_id\":7,".utf8)])
        XCTAssertThrowsError(try WatchmanSetup.decode(payload: seen.all[0] ?? Data()))
        withExtendedLifetime(held) {}
    }

    /// A record whose envelope does not open delivers nothing (the screen keeps the last one) and is logged.
    func testUnopenableRecordIsLogged() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        try apply([record(goal: "Ship billing", seq: 1)], to: store)
        try store.writer.write { db in
            try db.execute(sql: "UPDATE slice_records SET payload = ?", arguments: [Data([0, 1, 2])])
        }
        let lines = Lines()
        let seen = Seen()
        let held = OrchestratorSetupReader(store: store) { line in lines.add(line) }
            .observeSetup(workbenchID: 7) { seen.take($0) }
        XCTAssertEqual(seen.all, [], "nothing delivered")
        XCTAssertEqual(lines.all.count, 1)
        XCTAssertTrue(lines.all.first?.hasPrefix("orchestrator_setup-7 does not open") == true, "\(lines.all)")
        withExtendedLifetime(held) {}
    }

    func testReleasedTokenStops() async throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let reader = OrchestratorSetupReader(store: store)
        let released = Seen()
        let kept = Seen()
        var held: AnyObject? = reader.observeSetup(workbenchID: 7) { released.take($0) }
        let other = reader.observeSetup(workbenchID: 7) { kept.take($0) }
        _ = await kept.next()
        XCTAssertNotNil(held)
        held = nil
        try apply([record(goal: "Ship billing", seq: 1)], to: store)
        _ = await kept.next()
        XCTAssertEqual(goals(kept.all), [nil, "Ship billing"])
        XCTAssertEqual(released.all, [nil], "nothing comes after the token is released")
        withExtendedLifetime(other) {}
    }

    func testSetupRecordForThePage() {
        let payload = Data("""
        {"workbench_id":7,"instructions":"Run make test.","procedure":"Spec, then plan.",
        "columns":[{"id":1,"title":"To Do","status":"todo","description":"Ready"}],"goal":"",
        "watchman":{"settings":{}},"limits_truncated":true}
        """.utf8)
        XCTAssertEqual(
            OrchestratorSetup.decode(payload),
            OrchestratorSetup(
                workbenchID: 7, instructions: "Run make test.", procedure: "Spec, then plan.",
                columns: [.init(id: 1, title: "To Do", status: "todo", description: "Ready")], limitsTruncated: true
            )
        )
        XCTAssertNil(OrchestratorSetup.decode(Data("not json".utf8)), "a garbled record shows no page content")
        XCTAssertNil(OrchestratorSetup.decode(nil))
    }

    func testActParamsWire() throws {
        let confirm = try OrchestratorActParams.confirm(requestID: "r1", actionID: 5, approve: true, argsSHA256: "abc")
            .wireParams()
        XCTAssertEqual(confirm["command"], .string("orchestrator.confirm"))
        XCTAssertEqual(
            confirm["params"],
            .object(["request_id": .string("r1"), "action_id": .integer(5), "decision": .string("approve"),
                     "args_sha256": .string("abc")])
        )
        let merged = try OrchestratorActParams.merged(requestID: "r2", item: 9, anyway: false).wireParams()
        XCTAssertEqual(
            merged["params"], .object(["request_id": .string("r2"), "item": .integer(9), "anyway": .bool(false)])
        )
        let undo = try OrchestratorActParams.undo(requestID: "r3", workbenchID: 7, actionID: 4).wireParams()
        XCTAssertEqual(
            undo["params"],
            .object(["request_id": .string("r3"), "workbench_id": .integer(7), "action_id": .integer(4)])
        )
    }
}

/// Lines a reader reported, from any thread.
private final class Lines: @unchecked Sendable {
    private let lock = NSLock()
    private var lines: [String] = []

    var all: [String] { lock.withLock { lines } }

    func add(_ line: String) { lock.withLock { lines.append(line) } }
}
