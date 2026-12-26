import Foundation
import GRDB
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// The first load's two values in `replica_meta` (#3549): the hub's hint and the phone's pending mark. Only a link
/// creates a mark; a hint counts for its own link only, and `ready` is final for a link and an epoch.
final class FirstLoadStoreTests: XCTestCase {
    private let linkA = "link-a"
    private let linkB = "link-b"

    private func makeStore() throws -> ReplicaStore {
        try ReplicaStore.inMemory(opener: TestE2E.opener())
    }

    private func hint(
        _ link: String, epoch: UInt32 = 3, ready: Bool = false, kinds: [String: Int]? = nil, missing: [String]? = nil
    ) -> FirstLoadHint {
        FirstLoadHint(link: link, epoch: epoch, ready: ready, kinds: kinds, missing: missing)
    }

    private func decodeStamp(_ data: Data) throws -> ReplicaStore.HeartbeatStamp {
        try RelayCoder.makeDecoder().decode(ReplicaStore.HeartbeatStamp.self, from: data)
    }

    // MARK: - The wire

    /// The Go hub writes the same bytes' shape (`internal/hub/wire`).
    func testTheSharedFixtureDecodes() throws {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // WatchtowerSyncTests
            .deletingLastPathComponent() // Tests
            .appendingPathComponent("Fixtures/link/first_load_stamp.json")

        let stamp = try decodeStamp(Data(contentsOf: url))

        XCTAssertEqual(stamp.updatedAt, Date(timeIntervalSince1970: 1_798_106_400))
        let hint = try XCTUnwrap(stamp.firstLoad)
        XCTAssertEqual(hint.link, "bGluay1ub25jZQ")
        XCTAssertEqual(hint.epoch, 3)
        XCTAssertTrue(hint.ready)
        XCTAssertEqual(hint.kinds?["inbox_card"], 240)
        XCTAssertEqual(hint.kinds?["workbench"], 3)
        XCTAssertEqual(hint.missing, ["calendar_event"])
    }

    func testAMalformedHintKeepsTheStamp() throws {
        for malformed in ["7", #"{"link":"link-a"}"#, "null"] {
            let stamp = try decodeStamp(Data(#"{"updated_at":1700000000,"first_load":\#(malformed)}"#.utf8))
            XCTAssertEqual(stamp.updatedAt, Date(timeIntervalSince1970: 1_700_000_000), malformed)
            XCTAssertNil(stamp.firstLoad, malformed)
        }
    }

    // MARK: - The hint

    func testAHintBeforeTheMarkIsKept() throws {
        let store = try makeStore()
        try store.noteFirstLoadHint(hint(linkA))
        XCTAssertNil(try store.firstLoadMark(), "a hint creates no mark")

        try store.beginFirstLoad(link: linkA)

        XCTAssertEqual(try store.firstLoadHint(link: linkA), hint(linkA))
        XCTAssertNotNil(try store.firstLoadMark())
    }

    func testAForeignHintIsIgnored() throws {
        let marked = try makeStore()
        try marked.beginFirstLoad(link: linkB)
        try marked.noteFirstLoadHint(hint(linkA))
        XCTAssertNil(try marked.firstLoadHint(link: linkA))
        XCTAssertNil(try marked.firstLoadMark()?.sinceEpoch)

        let relinked = try makeStore()
        try relinked.noteFirstLoadHint(hint(linkA))
        XCTAssertNil(try relinked.firstLoadHint(link: linkB), "another link's hint is not shown")
        try relinked.beginFirstLoad(link: linkB)
        XCTAssertNil(try relinked.firstLoadHint(link: linkA), "the new mark drops it")
        XCTAssertNil(try relinked.firstLoadMark()?.sinceEpoch)
    }

    func testReadyIsFinalForItsLinkAndEpoch() throws {
        let store = try makeStore()
        try store.beginFirstLoad(link: linkA)
        let first = hint(linkA, ready: true, kinds: ["workbench": 3], missing: ["calendar_event"])
        try store.noteFirstLoadHint(first)

        try store.noteFirstLoadHint(hint(linkA, ready: false, kinds: ["workbench": 9]))
        XCTAssertEqual(try store.firstLoadHint(link: linkA), first, "a not-ready copy is ignored whole")

        try store.noteFirstLoadHint(hint(linkA, ready: true, kinds: ["workbench": 3]))
        XCTAssertEqual(try store.firstLoadHint(link: linkA)?.ready, true)
        XCTAssertNil(try store.firstLoadHint(link: linkA)?.missing, "between two ready copies the later read wins")
    }

    func testAHigherEpochReplacesReady() throws {
        let store = try makeStore()
        try store.beginFirstLoad(link: linkA)
        try store.noteFirstLoadHint(hint(linkA, epoch: 3, ready: true, kinds: ["workbench": 3]))

        try store.noteFirstLoadHint(hint(linkA, epoch: 4, ready: false))
        XCTAssertEqual(try store.firstLoadHint(link: linkA), hint(linkA, epoch: 4, ready: false), "kinds go too")

        try store.noteFirstLoadHint(hint(linkA, epoch: 3, ready: true))
        XCTAssertEqual(try store.firstLoadHint(link: linkA), hint(linkA, epoch: 4, ready: false))
    }

    func testACountOnlyInAnEarlierCopyIsKept() throws {
        let store = try makeStore()
        try store.beginFirstLoad(link: linkA)
        try store.noteFirstLoadHint(hint(linkA, kinds: ["workbench": 3], missing: ["calendar_event"]))

        try store.noteFirstLoadHint(hint(linkA))

        XCTAssertEqual(try store.firstLoadHint(link: linkA), hint(linkA, kinds: ["workbench": 3]))
    }

    // MARK: - The mark

    func testSinceEpochIsTheFirstHints() throws {
        let store = try makeStore()
        try store.beginFirstLoad(link: linkA)
        XCTAssertNil(try store.firstLoadMark()?.sinceEpoch, "no hint yet")
        try store.noteFirstLoadHint(hint(linkA, epoch: 3))
        try store.noteFirstLoadHint(hint(linkA, epoch: 4))
        XCTAssertEqual(try store.firstLoadMark()?.sinceEpoch, 3)

        let early = try makeStore()
        try early.noteFirstLoadHint(hint(linkA, epoch: 3))
        try early.beginFirstLoad(link: linkA)
        XCTAssertEqual(try early.firstLoadMark()?.sinceEpoch, 3)
    }

    func testNothingCreatesAMark() throws {
        let store = try makeStore()
        try store.beginFirstLoad(link: linkA)
        try store.endFirstLoad()

        try store.raiseFirstLoadPercent(62, link: linkA)
        XCTAssertNil(try store.firstLoadMark())
        try store.noteFirstLoadOpenedEarly(link: linkA)
        XCTAssertNil(try store.firstLoadMark())
        try store.noteFirstLoadHint(hint(linkA))
        XCTAssertNil(try store.firstLoadMark())
    }

    func testPercentNeverGoesBackAndStopsAt99() throws {
        let store = try makeStore()
        try store.beginFirstLoad(link: linkA)
        try store.raiseFirstLoadPercent(-5, link: linkA)
        XCTAssertEqual(try store.firstLoadMark()?.percent, 0)
        for (raised, shown) in [(62, 62), (40, 62), (100, 99)] {
            try store.raiseFirstLoadPercent(raised, link: linkA)
            XCTAssertEqual(try store.firstLoadMark()?.percent, shown, "raised to \(raised)")
        }
    }

    func testAReLinkReplacesTheMark() throws {
        let store = try makeStore()
        try store.beginFirstLoad(link: linkA)
        try store.raiseFirstLoadPercent(62, link: linkA)
        try store.noteFirstLoadOpenedEarly(link: linkA)
        let mark = FirstLoadMark(link: linkA, sinceEpoch: nil, percent: 62, openedEarly: true)
        XCTAssertEqual(try store.firstLoadMark(), mark)

        try store.beginFirstLoad(link: linkA)
        XCTAssertEqual(try store.firstLoadMark(), mark, "the same link keeps its mark")

        try store.beginFirstLoad(link: linkB)
        let replaced = FirstLoadMark(link: linkB, sinceEpoch: nil, percent: 0, openedEarly: false)
        XCTAssertEqual(try store.firstLoadMark(), replaced)

        // Late calls of the earlier link's screen.
        try store.raiseFirstLoadPercent(80, link: linkA)
        try store.noteFirstLoadOpenedEarly(link: linkA)
        XCTAssertEqual(try store.firstLoadMark(), replaced)
    }

    /// The new transport's zone is empty and filled again: the old one's `ready` says nothing about it.
    func testARouteChangeDropsTheHintAndKeepsTheMark() throws {
        let store = try makeStore()
        try store.adoptRoute("cloudkit")
        try store.beginFirstLoad(link: linkA)
        try store.noteFirstLoadHint(hint(linkA, epoch: 3, ready: true, kinds: ["workbench": 3]))
        try store.raiseFirstLoadPercent(62, link: linkA)

        XCTAssertFalse(try store.adoptRoute("cloudkit"))
        XCTAssertNotNil(try store.firstLoadHint(link: linkA), "the same route keeps it")

        XCTAssertTrue(try store.adoptRoute("relay"))
        XCTAssertNil(try store.firstLoadHint(link: linkA))
        XCTAssertEqual(
            try store.firstLoadMark(), FirstLoadMark(link: linkA, sinceEpoch: 3, percent: 62, openedEarly: false))

        let refill = hint(linkA, epoch: 3, ready: false)
        try store.noteFirstLoadHint(refill)
        XCTAssertEqual(try store.firstLoadHint(link: linkA), refill, "the new transport's not-ready hint is taken")
    }

    func testTheMarkSurvivesReopening() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("first-load-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("replica.db").path
        let stored = hint(linkA, kinds: ["inbox_card": 240])
        do {
            let store = try ReplicaStore(path: path, opener: TestE2E.opener())
            try store.beginFirstLoad(link: linkA)
            try store.noteFirstLoadHint(stored)
            try store.raiseFirstLoadPercent(62, link: linkA)
            try store.noteFirstLoadOpenedEarly(link: linkA)
        }

        let reopened = try ReplicaStore(path: path, opener: TestE2E.opener())

        XCTAssertEqual(
            try reopened.firstLoadMark(), FirstLoadMark(link: linkA, sinceEpoch: 3, percent: 62, openedEarly: true))
        XCTAssertEqual(try reopened.firstLoadHint(link: linkA), stored)
    }

    /// A value this build cannot read is absent, so a new link or hint writes over it and no link is blocked.
    func testAnUnreadableValueReadsAsAbsent() throws {
        let store = try makeStore()
        try store.writer.write { db in
            try db.execute(sql: """
                INSERT INTO replica_meta (key, value) VALUES ('first_load_mark', '7'), ('first_load_hint', '7')
                """)
        }
        XCTAssertNil(try store.firstLoadMark())
        XCTAssertNil(try store.firstLoadHint(link: linkA))

        try store.beginFirstLoad(link: linkA)
        try store.noteFirstLoadHint(hint(linkA))

        XCTAssertEqual(
            try store.firstLoadMark(), FirstLoadMark(link: linkA, sinceEpoch: 3, percent: 0, openedEarly: false))
        XCTAssertEqual(try store.firstLoadHint(link: linkA), hint(linkA))
    }

    // MARK: - Received rows

    func testSliceCountsByKind() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: TestE2E.phoneStore(epochs: [2, 3])))
        let rows: [(SliceKind, String, UInt32)] = [(.workbench, "1", 3), (.workbench, "2", 3), (.inboxCard, "1", 2)]
        let sealed = try rows.enumerated().map { index, row in
            try TestE2E.sealedDataRecord(
                CloudRecord(
                    recordName: row.0.recordName(id: row.1), zone: .data, kind: row.0.rawValue,
                    modifiedAt: Date(timeIntervalSince1970: 1_700_000_000), payload: Data("{}".utf8)),
                epoch: row.2, seq: UInt64(index + 1))
        }
        try store.apply(CloudChangeBatch(changed: sealed, deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))

        XCTAssertEqual(try store.sliceCounts(sinceEpoch: 0), [:], "a record not opened yet has no kind")
        // The hydrator opens them right after the apply.
        try store.indexPending()

        XCTAssertEqual(try store.sliceCounts(sinceEpoch: 0), ["workbench": 2, "inbox_card": 1])
        XCTAssertEqual(try store.sliceCounts(sinceEpoch: 3), ["workbench": 2])

        XCTAssertNil(try store.firstLoadSnapshot(), "no mark")
        try store.beginFirstLoad(link: linkA)
        var mark = FirstLoadMark(link: linkA, sinceEpoch: nil, percent: 0, openedEarly: false)
        XCTAssertEqual(
            try store.firstLoadSnapshot(),
            FirstLoadSnapshot(mark: mark, hint: nil, counts: ["workbench": 2, "inbox_card": 1]))
        try store.noteFirstLoadHint(hint(linkA, epoch: 3))
        mark.sinceEpoch = 3
        XCTAssertEqual(
            try store.firstLoadSnapshot(),
            FirstLoadSnapshot(mark: mark, hint: hint(linkA, epoch: 3), counts: ["workbench": 2]))
    }
}
