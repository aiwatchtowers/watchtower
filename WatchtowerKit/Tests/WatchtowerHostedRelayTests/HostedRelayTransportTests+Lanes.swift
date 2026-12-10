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
}
