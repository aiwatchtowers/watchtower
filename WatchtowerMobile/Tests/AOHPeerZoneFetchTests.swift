import Foundation
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerRelayProto
import XCTest
@testable import WatchtowerMobile

/// The phone's read of the workspace's relay zone (AOH Task 31): pages from the last sequence, keeps only the
/// lease, the removals and the keyboxes, drops deleted names, reads a deleted zone as gone, starts over on an
/// expired cursor, and keeps its last state when a read fails mid-way.
@MainActor
final class AOHPeerZoneFetchTests: XCTestCase {
    /// Answers each `changes` call from `script` in order and records the requests.
    final class Script: @unchecked Sendable {
        private let lock = NSLock()
        private var answers: [Result<Relay_V1_ChangesResult, Error>]
        private(set) var requests: [Relay_V1_Changes] = []

        init(_ answers: [Result<Relay_V1_ChangesResult, Error>]) { self.answers = answers }

        func next(_ request: Relay_V1_Changes) throws -> Relay_V1_ChangesResult {
            lock.lock()
            defer { lock.unlock() }
            requests.append(request)
            guard !answers.isEmpty else { throw HostedRelayError.unreachable }
            return try answers.removeFirst().get()
        }

        func add(_ more: [Result<Relay_V1_ChangesResult, Error>]) {
            lock.lock()
            answers += more
            lock.unlock()
        }
    }

    private func page(_ changed: [(String, Int64)], deleted: [String] = [], seq: UInt64, more: Bool = false) -> Relay_V1_ChangesResult {
        var result = Relay_V1_ChangesResult()
        result.changed = changed.map { name, saved in
            var record = Relay_V1_Record()
            record.name = name
            record.envelope = Data(name.utf8)
            record.serverSavedAtMs = saved
            return record
        }
        result.deleted = deleted
        result.newSeq = seq
        result.more = more
        return result
    }

    private func fetch(_ script: Script, maxPages: Int = 50) -> AOHPeerZoneFetch {
        AOHPeerZoneFetch(changes: { try script.next($0) }, maxPages: maxPages)
    }

    private func names(_ read: AOHPeerZoneRead) -> [String]? {
        guard case let .records(records) = read else { return nil }
        return records.map(\.name)
    }

    func testAFirstReadResyncsPagesAndKeepsOnlyWhatThePhoneReads() async {
        let script = Script([
            .success(page([("lease", 1_000), ("mem/briefing", 1_000)], seq: 4, more: true)),
            .success(page([("removed/host-pi", 2_000), ("kb/member/3", 2_000)], seq: 7))
        ])
        let read = await fetch(script).read(zone: "peer/ws-1")
        XCTAssertEqual(names(read), ["kb/member/3", "lease", "removed/host-pi"])
        XCTAssertEqual(script.requests.map(\.sinceSeq), [0, 4])
        XCTAssertEqual(script.requests.map(\.resync), [true, true], "every page of a whole-zone scan resyncs")
        XCTAssertEqual(Set(script.requests.map(\.zone)), ["peer/ws-1"])
        if case let .records(records) = read {
            XCTAssertEqual(records.first { $0.name == "lease" }?.savedAt, Date(timeIntervalSince1970: 1), "the relay's save time, in ms")
            XCTAssertEqual(records.first { $0.name == "lease" }?.sealed, Data("lease".utf8))
        }
    }

    func testTheNextReadGoesOnFromTheCursorAndDropsDeletedNames() async {
        let script = Script([.success(page([("lease", 1_000), ("removed/host-pi", 1_000)], seq: 5))])
        let zone = fetch(script)
        _ = await zone.read(zone: "peer/ws-1")
        script.add([.success(page([], deleted: ["removed/host-pi"], seq: 6))])
        let second = await zone.read(zone: "peer/ws-1")
        XCTAssertEqual(names(second), ["lease"])
        XCTAssertEqual(script.requests.last?.sinceSeq, 5)
        XCTAssertEqual(script.requests.last?.resync, false)
    }

    func testADeletedZoneIsGoneAndTheNextReadStartsOver() async {
        let script = Script([
            .success(page([("lease", 1_000)], seq: 5)),
            .failure(HostedRelayError.server(code: .notFound, retryAfter: nil))
        ])
        let zone = fetch(script)
        _ = await zone.read(zone: "peer/ws-1")
        let gone = await zone.read(zone: "peer/ws-1")
        guard case .gone = gone else { return XCTFail("NOT_FOUND is the zone deleted: \(gone)") }
        script.add([.success(page([], seq: 0))])
        _ = await zone.read(zone: "peer/ws-1")
        XCTAssertEqual(script.requests.last?.sinceSeq, 0)
        XCTAssertEqual(script.requests.last?.resync, true)
    }

    func testAnExpiredCursorReadsTheWholeZoneAgainInTheSameCall() async {
        let script = Script([.success(page([("lease", 1_000), ("removed/host-old", 1_000)], seq: 5))])
        let zone = fetch(script)
        _ = await zone.read(zone: "peer/ws-1")
        script.add([
            .failure(HostedRelayError.server(code: .tokenExpired, retryAfter: nil)),
            .success(page([("lease", 3_000)], seq: 9))
        ])
        let read = await zone.read(zone: "peer/ws-1")
        XCTAssertEqual(names(read), ["lease"], "the whole zone again: what it no longer holds is gone")
        XCTAssertEqual(script.requests.suffix(2).map(\.sinceSeq), [5, 0])
        XCTAssertEqual(script.requests.suffix(2).map(\.resync), [false, true])
    }

    func testAReadCutMidWayFailsAndKeepsTheLastCursor() async {
        let script = Script([.success(page([("lease", 1_000)], seq: 5))])
        let zone = fetch(script)
        _ = await zone.read(zone: "peer/ws-1")
        script.add([.success(page([("removed/host-pi", 2_000)], seq: 6, more: true)), .failure(HostedRelayError.unreachable)])
        let cut = await zone.read(zone: "peer/ws-1")
        guard case .failed = cut else { return XCTFail("a cut read is a failed read: \(cut)") }
        script.add([.success(page([], seq: 5))])
        let next = await zone.read(zone: "peer/ws-1")
        XCTAssertEqual(script.requests.last?.sinceSeq, 5, "the half-read page is read again")
        XCTAssertEqual(names(next), ["lease"])
    }

    /// A relay still saying "more" at the page cap: the read fails (half a zone is no view of it), keeps the
    /// cursor it reached, and the next read goes on from there still resyncing.
    func testAScanCutAtThePageCapFailsAndTheNextReadGoesOn() async {
        let script = Script([
            .success(page([("lease", 1_000)], seq: 4, more: true)),
            .success(page([], seq: 6, more: true))
        ])
        let zone = fetch(script, maxPages: 2)
        let cut = await zone.read(zone: "peer/ws-1")
        guard case .failed = cut else { return XCTFail("a scan cut at the cap is not a view: \(cut)") }
        script.add([.success(page([("removed/host-pi", 2_000)], seq: 8))])
        let next = await zone.read(zone: "peer/ws-1")
        XCTAssertEqual(names(next), ["lease", "removed/host-pi"])
        XCTAssertEqual(script.requests.last?.sinceSeq, 6)
        XCTAssertEqual(script.requests.last?.resync, true, "the scan from 0 goes on resyncing")
    }

    /// Two reads of the zone at once (a refresh and a resend's recheck) share one relay read and its answer.
    func testTwoReadsAtOnceShareOneRelayRead() async {
        let script = Script([.success(page([("lease", 1_000)], seq: 5))])
        let zone = fetch(script)
        // Main-actor tasks start in the order made: the second read asks while the first runs. `async let` children start
        // on the global pool, so on a busy machine the second could ask once the first had ended.
        let first = Task { await zone.read(zone: "peer/ws-1") }
        let second = Task { await zone.read(zone: "peer/ws-1") }
        let (one, two) = await (first.value, second.value)
        XCTAssertEqual(names(one), ["lease"])
        XCTAssertEqual(names(two), ["lease"])
        XCTAssertEqual(script.requests.count, 1)
    }

    /// Two reads of another zone while one zone is read: both wait for it, then share one read of their own zone.
    func testReadsOfAnotherZoneWaitThenShareOneRead() async {
        let script = Script([.success(page([("lease", 1_000)], seq: 5)), .success(page([("removed/x", 1_001)], seq: 2))])
        let zone = fetch(script)
        // Main-actor tasks start in the order made: ws-1's read is running when both ws-2 reads ask.
        let first = Task { await zone.read(zone: "peer/ws-1") }
        let second = Task { await zone.read(zone: "peer/ws-2") }
        let third = Task { await zone.read(zone: "peer/ws-2") }
        let (one, two, three) = await (first.value, second.value, third.value)
        XCTAssertEqual(names(one), ["lease"])
        XCTAssertEqual(names(two), ["removed/x"])
        XCTAssertEqual(names(three), ["removed/x"])
        XCTAssertEqual(script.requests.count, 2, "one relay read per zone")
    }

    func testNoRelayAndOtherRefusalsFail() async {
        let off = AOHPeerZoneFetch(changes: nil)
        guard case .failed = await off.read(zone: "peer/ws-1") else { return XCTFail("no relay") }
        let refused = fetch(Script([.failure(HostedRelayError.server(code: .forbidden, retryAfter: nil))]))
        guard case .failed = await refused.read(zone: "peer/ws-1") else { return XCTFail("a refusal is not a removal") }
    }

    func testAnotherZoneStartsFromScratch() async {
        let script = Script([.success(page([("lease", 1_000)], seq: 5)), .success(page([], seq: 1))])
        let zone = fetch(script)
        _ = await zone.read(zone: "peer/ws-1")
        let other = await zone.read(zone: "peer/ws-2")
        XCTAssertEqual(names(other), [])
        XCTAssertEqual(script.requests.last?.sinceSeq, 0)
    }
}
