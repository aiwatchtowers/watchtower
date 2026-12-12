import Foundation
import os
@testable import WatchtowerHostedRelay
import WatchtowerHostedRelayTesting
import WatchtowerRelayProto
@testable import WatchtowerSync
import XCTest

/// #2771: a pull reads each owed zone in its own lane. A zone owed again while another zone's lane still runs is read
/// again at once once its own lane is done (the mailbox carries the Mac's heartbeat copy, which must not wait for an
/// overnight data-zone tail); one zone is never read by two lanes at once, and the pull ends when no lane runs and
/// nothing is owed.
extension HostedRelayTransportTests {
    /// The zones of every buffered page, in order.
    func recordPageZones(_ transport: HostedRelayTransport) async -> OSAllocatedUnfairLock<[CloudZoneID]> {
        let zones = OSAllocatedUnfairLock<[CloudZoneID]>(initialState: [])
        await transport.setPageBufferedHandler { zone in zones.withLock { $0.append(zone) } }
        return zones
    }

    /// A transport that read both zones once, its HTTP behind an interceptor.
    struct LaneRig {
        let transport: HostedRelayTransport
        let store: TransportStore
        let log: TransportEventLog
        let intercepting: InterceptingRelayHTTP
        let mac: HostedRelayClient
        let phone: HostedRelayClient
    }

    func readBothZones() async throws -> LaneRig {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        try await macSave(mac, dataZone(mac), "d1")
        try await macSave(mac, mailbox(mac, phone), "m1")
        let store = try TransportStore.inMemory()
        let (transport, log) = try await makeTransport(phone, mac: mac, store: store)
        try await transport.pull()
        return LaneRig(transport: transport, store: store, log: log, intercepting: intercepting, mac: mac, phone: phone)
    }

    func names(_ store: TransportStore, _ zone: CloudZoneID) throws -> [String] {
        try store.changes(in: zone, since: nil).changed.map(\.recordName).sorted()
    }

    func testMailboxOwedDuringALongDataPullIsPulledAgainAtOnce() async throws {
        let rig = try await readBothZones()
        let (transport, store, log, intercepting, mac, phone) = (rig.transport, rig.store, rig.log, rig.intercepting, rig.mac, rig.phone)
        let data = dataZone(mac)
        let mailboxZone = mailbox(mac, phone)
        try await macSave(mac, data, "d2")
        try await macSave(mac, mailboxZone, "m2")
        let pages = await recordPageZones(transport)
        let fetchesBefore = log.fetches

        // The data zone's page is held: a long overnight tail.
        // Released on every path, a failed wait too: a held request left behind would hang the pull.
        defer { intercepting.release() }
        intercepting.holdNext { request in
            if case .changes(let changes) = request.op { return changes.zone == data }
            return false
        }
        let pull = Task { try await transport.pull() }
        await settle("the mailbox lane buffered its page while the data page is held") {
            pages.withLock { $0 } == [.relay] && intercepting.holding
        }

        // The hub's newer heartbeat copy lands in the mailbox mid-pull.
        let seq = try await macSave(mac, mailboxZone, "m3")
        let event = Task { await self.deliver(transport, .zoneChanged(zone: mailboxZone, seq: seq)) }
        await settle("the mailbox is read again before the data page comes") {
            pages.withLock { $0 } == [.relay, .relay]
        }
        XCTAssertTrue(intercepting.holding, "the data page is still held")
        XCTAssertEqual(try names(store, .relay), ["m1", "m2", "m3"], "the newer copy is buffered mid data pull")
        XCTAssertEqual(log.fetches, fetchesBefore, "the engine is told only at the end")

        intercepting.release()
        try await pull.value
        await event.value

        XCTAssertEqual(try names(store, .data), ["d1", "d2"])
        XCTAssertEqual(pages.withLock { $0 }, [.relay, .relay, .data])
        XCTAssertEqual(log.fetches, fetchesBefore + 1, "the round ends with one engine call")
    }

    func testDataOwedDuringItsOwnPullIsReadAfterItsLaneEndsNeverAlongside() async throws {
        let rig = try await readBothZones()
        let (transport, store, log, intercepting, mac, phone) = (rig.transport, rig.store, rig.log, rig.intercepting, rig.mac, rig.phone)
        let data = dataZone(mac)
        let mailboxZone = mailbox(mac, phone)
        try await macSave(mac, data, "d2")
        try await macSave(mac, mailboxZone, "m2")
        let pages = await recordPageZones(transport)
        let fetchesBefore = log.fetches
        let dataReadsBefore = try changesSinces(data)

        // Released on every path, a failed wait too: a held request left behind would hang the pull.
        defer { intercepting.release() }
        intercepting.holdNext { request in
            if case .changes(let changes) = request.op { return changes.zone == data }
            return false
        }
        let pull = Task { try await transport.pull() }
        await settle("the mailbox lane is done while the data page is held") {
            pages.withLock { $0 } == [.relay] && intercepting.holding
        }

        let seq = try await macSave(mac, data, "d3")
        let event = Task { await self.deliver(transport, .zoneChanged(zone: data, seq: seq)) }
        await settle("the data event joined the pull") { await transport.zonesToPull.contains(.data) }
        // Give the pull every chance to start a second data read alongside the held one.
        for _ in 0..<1_000 { await Task.yield() }
        XCTAssertEqual(try changesSinces(data), dataReadsBefore, "no data read alongside the held one")
        XCTAssertTrue(intercepting.holding)

        intercepting.release()
        try await pull.value
        await event.value

        XCTAssertEqual(try names(store, .data), ["d1", "d2", "d3"], "the owed data read ran after the lane ended")
        let reads = try changesSinces(data).dropFirst(dataReadsBefore.count)
        XCTAssertEqual(reads.count, 2, "the held read, then one read from its cursor")
        XCTAssertLessThan(try XCTUnwrap(reads.first), try XCTUnwrap(reads.last), "the second read starts past the first")
        XCTAssertEqual(log.fetches, fetchesBefore + 1, "one engine call for the whole round")
    }

    /// Through the session's reader, which hands this transport its events one at a time: a data event whose pull is
    /// held mid-page (its attachment's download) does not hold the next event, so the mailbox's (the Mac's heartbeat
    /// copy) is read and buffered while the data pull still waits.
    func testSocketMailboxEventDuringAHeldDataPullIsBufferedAtOnce() async throws {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        let data = dataZone(mac)
        let mailboxZone = mailbox(mac, phone)
        try await macSave(mac, data, "d1")
        try await macSave(mac, mailboxZone, "m1")
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        await transport.start()
        await waitUntilLive(await transport.session)
        await settle("the connect's first reads ended") {
            await transport.pullTask == nil
                && (try? self.names(store, .data)) == ["d1"] && (try? self.names(store, .relay)) == ["m1"]
        }
        let pages = await recordPageZones(transport)

        // The data pull's page waits on its attachment's download: a long data-zone read.
        defer { intercepting.releaseGet() }
        intercepting.holdNextGet { _ in true }
        let attachment = try await macUpload(mac, data, Data("blob".utf8))
        try await macSave(mac, data, "d2", attachmentID: attachment)
        await settle("the data event's pull is held on the download") { intercepting.holdingGet }

        try await macSave(mac, mailboxZone, "m2")
        // The page callback fires after the page's transaction: wait for it, not only for the stored record.
        await settle("the mailbox event is read and announced while the data pull is held") {
            pages.withLock { $0 } == [.relay] && (try? self.names(store, .relay)) == ["m1", "m2"]
        }
        XCTAssertTrue(intercepting.holdingGet, "the data pull still waits")
        XCTAssertEqual(pages.withLock { $0 }, [.relay], "the mailbox page is announced before the data page")
        XCTAssertEqual(try names(store, .data), ["d1"])

        intercepting.releaseGet()
        await settle("the data pull ends") { (try? self.names(store, .data)) == ["d1", "d2"] }
    }

    // MARK: - A lane fails while another still runs

    /// The pull whose mailbox read failed (the first `failing` ones do) while its data page is still held.
    private func failTheMailboxBesideHeldData(
        _ rig: LaneRig, failing: Int
    ) async throws -> (pull: Task<Void, any Error>, mailboxReads: OSAllocatedUnfairLock<Int>) {
        let data = dataZone(rig.mac)
        try await macSave(rig.mac, data, "d2")
        rig.intercepting.holdNext { request in
            if case .changes(let changes) = request.op { return changes.zone == data }
            return false
        }
        let reads = failReads(rig.intercepting, mailbox(rig.mac, rig.phone), times: failing)
        let transport = rig.transport
        let pull = Task { try await transport.pull() }
        await settle("the mailbox read failed while the data page is held") {
            reads.withLock { $0 } == 1 && rig.intercepting.holding
        }
        // Give the pull every chance to take the failure in.
        for _ in 0..<1_000 { await Task.yield() }
        return (pull, reads)
    }

    private func assertFails(_ pull: Task<Void, any Error>, _ what: String, line: UInt = #line) async {
        do {
            try await pull.value
            XCTFail("\(what) did not fail", line: line)
        } catch {
            XCTAssertFalse(error is CancellationError, "\(what) failed with the mailbox read's failure", line: line)
        }
    }

    /// The mailbox read fails at the start of a long data pull; the Mac's next heartbeat copy lands in the mailbox
    /// during it. Its event is read at once, not after the data zone; the pull still reports its first failure.
    func testMailboxEventAfterItsLaneFailedIsReadWhileTheDataPageIsHeld() async throws {
        let rig = try await readBothZones()
        let (transport, store, intercepting) = (rig.transport, rig.store, rig.intercepting)
        let mailboxZone = mailbox(rig.mac, rig.phone)
        defer { intercepting.release() }
        let (pull, reads) = try await failTheMailboxBesideHeldData(rig, failing: 1)
        let pages = await recordPageZones(transport)

        let seq = try await macSave(rig.mac, mailboxZone, "m2")
        await transport.handle(.zoneChanged(zone: mailboxZone, seq: seq))
        await settle("the mailbox is read before the data page comes") { pages.withLock { $0 } == [.relay] }
        XCTAssertTrue(intercepting.holding, "the data page is still held")
        XCTAssertEqual(try names(store, .relay), ["m1", "m2"])

        intercepting.release()
        await assertFails(pull, "the pull")
        await settle("nothing runs after the pull") { await transport.eventPullsIdle }
        XCTAssertEqual(try names(store, .data), ["d1", "d2"], "the data lane ran to its end")
        XCTAssertEqual(reads.withLock { $0 }, 2, "the failed read, then the event's, once")
    }

    /// With no new event the failed mailbox is not read again beside the held data page, not even for a fetch that
    /// joins the pull.
    func testAFailedLaneIsNotReadAgainBesideTheHeldDataPageWithoutANewEvent() async throws {
        let rig = try await readBothZones()
        let (transport, intercepting) = (rig.transport, rig.intercepting)
        defer { intercepting.release() }
        let (pull, reads) = try await failTheMailboxBesideHeldData(rig, failing: 1)
        XCTAssertEqual(reads.withLock { $0 }, 1, "no event: not read again")

        let fetch = Task { try await transport.pull(only: [.relay]) }
        await settle("the fetch joined the pull") { await transport.zonesToPull.contains(.relay) }
        for _ in 0..<1_000 { await Task.yield() }
        XCTAssertEqual(reads.withLock { $0 }, 1, "a fetch's zone starts no lane after a failure")
        XCTAssertTrue(intercepting.holding, "the data page is still held")

        intercepting.release()
        await assertFails(pull, "the pull")
        await assertFails(fetch, "the fetch that joined it")
        await settle("nothing runs after the pull") { await transport.eventPullsIdle }
        XCTAssertEqual(reads.withLock { $0 }, 1)
    }

    /// The event's read after the failure fails too: one read per event, beside the held data page and after it.
    func testAnEventsReadThatFailsAfterAFailedLaneIsNotRetried() async throws {
        let rig = try await readBothZones()
        let (transport, intercepting) = (rig.transport, rig.intercepting)
        let mailboxZone = mailbox(rig.mac, rig.phone)
        defer { intercepting.release() }
        let (pull, reads) = try await failTheMailboxBesideHeldData(rig, failing: 2)

        let seq = try await macSave(rig.mac, mailboxZone, "m2")
        await transport.handle(.zoneChanged(zone: mailboxZone, seq: seq))
        await settle("the event's read went out") { reads.withLock { $0 } == 2 }
        for _ in 0..<1_000 { await Task.yield() }
        XCTAssertEqual(reads.withLock { $0 }, 2, "not retried beside the held data page")
        XCTAssertTrue(intercepting.holding)

        intercepting.release()
        await assertFails(pull, "the pull")
        await settle("nothing runs after the pull") { await transport.eventPullsIdle }
        XCTAssertEqual(reads.withLock { $0 }, 2, "not retried after it")
    }
}
